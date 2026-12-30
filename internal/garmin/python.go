package garmin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"efb-connector/internal/crypto"
)

// MFASession holds a running Python subprocess that is waiting for an MFA
// code on stdin.  The Go side keeps it alive between the credential-submission
// HTTP request and the MFA-code-submission HTTP request.
type MFASession struct {
	cmd           *exec.Cmd
	stdin         io.WriteCloser
	stdout        *bufio.Scanner
	stderr        bytes.Buffer
	created       time.Time
	creds         GarminCredentials // as submitted; the store at TokenStorePath is written only on success
	tmpTokenDir   string            // temp token store the subprocess writes new tokens to
	encryptionKey []byte            // AES key for the permanent store (nil if disabled)
}

// PythonGarminProvider implements GarminProvider by shelling out to the
// garmin_fetch.py script.  Credentials are passed to the subprocess via stdin
// as a JSON object — never via environment variables — so that the process
// table remains clean in a multi-tenant environment.
type PythonGarminProvider struct {
	// scriptPath is the absolute or relative path to garmin_fetch.py.
	scriptPath string

	// encryptionKey is the AES-256 key used to encrypt/decrypt Garmin
	// OAuth token files at rest.  When nil, token encryption is disabled
	// (useful for tests).
	encryptionKey []byte

	// mfaSessions holds active MFA sessions keyed by user ID.
	mfaSessions   map[int64]*MFASession
	mfaSessionsMu sync.Mutex
	// closed is set by Close, under mfaSessionsMu, so a ValidateWithMFA
	// still in flight does not park a session nobody will ever reap.
	closed bool

	// mfaReadTimeout bounds each wait for a line from a validate-mfa
	// subprocess. MFAReadTimeout outside tests.
	mfaReadTimeout time.Duration

	// stopCleanup signals the cleanup goroutine to exit.
	stopCleanup chan struct{}
}

// NewPythonGarminProvider returns a PythonGarminProvider that invokes the
// Python script at scriptPath.  encryptionKey is the AES-256 key used to
// encrypt Garmin OAuth tokens at rest; pass nil to disable token encryption.
func NewPythonGarminProvider(scriptPath string, encryptionKey []byte) *PythonGarminProvider {
	p := &PythonGarminProvider{
		scriptPath:     scriptPath,
		encryptionKey:  encryptionKey,
		mfaSessions:    make(map[int64]*MFASession),
		stopCleanup:    make(chan struct{}),
		mfaReadTimeout: MFAReadTimeout,
	}
	go p.cleanupStaleMFASessions()
	return p
}

// Close stops the background cleanup goroutine and kills any active MFA
// sessions.  Safe to call multiple times.
func (p *PythonGarminProvider) Close() {
	select {
	case <-p.stopCleanup:
		// already closed
	default:
		close(p.stopCleanup)
	}

	p.mfaSessionsMu.Lock()
	p.closed = true
	sessions := p.mfaSessions
	p.mfaSessions = make(map[int64]*MFASession)
	p.mfaSessionsMu.Unlock()

	for _, s := range sessions {
		s.terminate()
	}
}

// terminate kills the session's subprocess, reaps it and removes its
// temp token dir. Callers remove the session from the map first and
// call this outside mfaSessionsMu: Wait can block, and holding the lock
// across it would stall every other user's MFA request.
func (s *MFASession) terminate() {
	_ = s.stdin.Close()
	_ = s.cmd.Process.Kill()
	_ = s.cmd.Wait()
	if s.tmpTokenDir != "" {
		_ = os.RemoveAll(s.tmpTokenDir)
	}
}

// MFAReadTimeout bounds each wait for a line from the validate-mfa
// subprocess. A Garmin SSO round trip takes seconds; a hung script would
// otherwise block the request (and its goroutine) forever. Handlers that
// call ValidateWithMFA or CompleteMFA size their write deadline from it.
const MFAReadTimeout = 60 * time.Second

// mfaWaitDelay bounds cmd.Wait after the validate-mfa subprocess exits (or
// is killed) while a grandchild still holds its stderr open.
const mfaWaitDelay = 5 * time.Second

// scanLine reads the next stdout line from the session's subprocess, giving
// up after timeout or when ctx is done. Giving up kills the subprocess, which
// closes its stdout and unblocks the pending Scan.
//
// ok reports whether a line was read. When it is false, reason says why we
// gave up: an ErrGarminUnavailable-wrapping error on timeout, a wrapped
// ctx.Err() on cancellation, or nil when the subprocess simply exited.
// Callers must return a non-nil reason as is — the subprocess's own output
// says nothing about why it stopped, so classifyError must not see it.
func (s *MFASession) scanLine(ctx context.Context, timeout time.Duration) (ok bool, reason error) {
	kill := func() { _ = s.cmd.Process.Kill() }
	timer := time.AfterFunc(timeout, kill)
	stop := context.AfterFunc(ctx, kill)

	ok = s.stdout.Scan()

	// A false Stop means the kill has run or is about to, even if Scan
	// returned a line first: the subprocess is (being) killed either way,
	// so the line is worthless.
	timerFired := !timer.Stop()
	ctxFired := !stop()
	switch {
	case ctxFired:
		return false, fmt.Errorf("garmin: gave up waiting for validate subprocess: %w", ctx.Err())
	case timerFired:
		return false, fmt.Errorf("%w: validate subprocess did not answer within %s", ErrGarminUnavailable, timeout)
	}
	return ok, nil
}

// stdinCreds is the JSON envelope written to the subprocess's stdin.
type stdinCreds struct {
	Email      string `json:"email"`
	Password   string `json:"password"`
	TokenStore string `json:"tokenstore"`
}

// listActivityJSON mirrors the JSON objects emitted by `garmin_fetch.py list
// --json`.
type listActivityJSON struct {
	ID           interface{} `json:"id"` // Garmin returns a number; use interface{} for robustness
	Name         string      `json:"name"`
	Type         string      `json:"type"`
	ParentTypeID *int        `json:"parent_type_id"` // Garmin's stable parent category ID; mapped onto Activity.ParentTypeID for per-category filtering in the sync engine
	Date         string      `json:"date"`           // "YYYY-MM-DD"
	StartTime    string      `json:"start_time"`     // "YYYY-MM-DD HH:MM:SS"
	StartLat     float64     `json:"start_lat"`
	StartLng     float64     `json:"start_lng"`
	EndLat       float64     `json:"end_lat"`
	EndLng       float64     `json:"end_lng"`
	Duration     float64     `json:"duration"` // seconds
	Distance     float64     `json:"distance"` // metres
}

// parentTypeID dereferences the optional parent id, yielding 0 when Garmin
// omitted it. Zero is safe: it matches no category, so such an activity falls
// through to the caller's conservative keep-it default.
func (r listActivityJSON) parentTypeID() int {
	if r.ParentTypeID == nil {
		return 0
	}
	return *r.ParentTypeID
}

// ListActivities runs `python <script> list --start <date> --end <date> --json`,
// writes the credentials to stdin and parses the returned JSON array.
//
// The window is sent as explicit dates, never as a day count: the script
// counts --days back from today, so a custom range in the past would be
// fetched as the most recent N days and the window filter below would drop
// all of it. Both dates are padded by a day, which the window filter trims
// again, so a boundary disagreement between Garmin's date query and
// startTimeLocal cannot cost an activity on the first or last day.
//
// The Python script emits a single-line `DIAGNOSTICS: {...}` envelope on
// stderr describing what Garmin returned *before* the water-sport filter
// was applied (raw count + de-duplicated typeKeys). We extract it for
// logging; failure to find or parse it is non-fatal.
func (p *PythonGarminProvider) ListActivities(
	ctx context.Context,
	creds GarminCredentials,
	start, end time.Time,
	opts ListOptions,
) ([]Activity, ListDiagnostics, error) {
	args := []string{
		"list",
		"--start=" + start.AddDate(0, 0, -1).Format("2006-01-02"),
		"--end=" + end.Add(-time.Nanosecond).AddDate(0, 0, 1).Format("2006-01-02"),
		"--json",
	}
	if opts.MatchByName {
		args = append(args, "--match-by-name")
		// One flag per keyword rather than a joined list: there is no
		// shell in between, so a keyword with spaces arrives intact. The
		// "--flag=value" form is deliberate: as two argv entries, argparse
		// would read a keyword like "-Kanu" as the next option and exit 2,
		// failing every sync for that user with an error that never
		// mentions keywords.
		for _, kw := range opts.NameKeywords {
			args = append(args, "--name-keyword="+kw)
		}
	}

	stdout, stderr, err := p.run(ctx, creds, args...)
	if err != nil {
		return nil, ListDiagnostics{}, classifyError(ctx, err, stderr)
	}

	diag := parseListDiagnostics(stderr)

	var raw []listActivityJSON
	if err := json.Unmarshal([]byte(stdout), &raw); err != nil {
		return nil, diag, fmt.Errorf("garmin: failed to parse list output: %w\nstdout: %s", err, stdout)
	}

	activities := make([]Activity, 0, len(raw))
	for _, r := range raw {
		id, err := toStringID(r.ID)
		if err != nil {
			return nil, diag, fmt.Errorf("garmin: unexpected activity id type: %w", err)
		}

		date, err := time.Parse("2006-01-02", r.Date)
		if err != nil {
			return nil, diag, fmt.Errorf("garmin: failed to parse activity date %q: %w", r.Date, err)
		}

		startTime := date // fallback to date-only
		if r.StartTime != "" {
			if st, err := time.Parse("2006-01-02 15:04:05", r.StartTime); err == nil {
				startTime = st
			}
		}

		activities = append(activities, Activity{
			ProviderID:   id,
			Name:         r.Name,
			Type:         r.Type,
			ParentTypeID: r.parentTypeID(),
			Date:         date,
			StartTime:    startTime,
			StartLat:     r.StartLat,
			StartLng:     r.StartLng,
			EndLat:       r.EndLat,
			EndLng:       r.EndLng,
			DurationSecs: r.Duration,
			DistanceM:    r.Distance,
		})
	}

	// Filter to requested window — the Python script works in whole days so
	// some activities may fall outside [start, end).
	var filtered []Activity
	for _, a := range activities {
		if !a.Date.Before(start.Truncate(24*time.Hour)) && a.Date.Before(end) {
			filtered = append(filtered, a)
		}
	}

	return filtered, diag, nil
}

// ListActivitiesRaw runs `python <script> list --days <N> --no-filter --json`,
// returning every activity Garmin reports (no water-sport filter). Used
// by the operator-only /internal/admin/users/{id}/garmin/activities-raw
// endpoint; not used by the sync engine.
func (p *PythonGarminProvider) ListActivitiesRaw(
	ctx context.Context,
	creds GarminCredentials,
	days int,
) ([]Activity, ListDiagnostics, error) {
	if days < 1 {
		days = 1
	}

	stdout, stderr, err := p.run(ctx, creds,
		"list",
		"--days", strconv.Itoa(days),
		"--no-filter",
		"--json",
	)
	if err != nil {
		return nil, ListDiagnostics{}, classifyError(ctx, err, stderr)
	}

	diag := parseListDiagnostics(stderr)

	var raw []listActivityJSON
	if err := json.Unmarshal([]byte(stdout), &raw); err != nil {
		return nil, diag, fmt.Errorf("garmin: failed to parse raw list output: %w\nstdout: %s", err, stdout)
	}

	activities := make([]Activity, 0, len(raw))
	for _, r := range raw {
		id, err := toStringID(r.ID)
		if err != nil {
			return nil, diag, fmt.Errorf("garmin: unexpected activity id type: %w", err)
		}

		date, _ := time.Parse("2006-01-02", r.Date)
		startTime := date
		if r.StartTime != "" {
			if st, err := time.Parse("2006-01-02 15:04:05", r.StartTime); err == nil {
				startTime = st
			}
		}

		activities = append(activities, Activity{
			ProviderID:   id,
			Name:         r.Name,
			Type:         r.Type,
			ParentTypeID: r.parentTypeID(),
			Date:         date,
			StartTime:    startTime,
			StartLat:     r.StartLat,
			StartLng:     r.StartLng,
			EndLat:       r.EndLat,
			EndLng:       r.EndLng,
			DurationSecs: r.Duration,
			DistanceM:    r.Distance,
		})
	}
	return activities, diag, nil
}

// parseListDiagnostics scans stderr for a `DIAGNOSTICS: <json>` line emitted
// by garmin_fetch.py and returns its contents. Returns the zero value
// silently if the marker is missing or malformed — diagnostics are
// best-effort and must not break the sync.
//
// Requires the marker at the start of a (TrimSpaced) line, not anywhere
// in it — guards against a Python traceback that happens to include the
// substring "DIAGNOSTICS: " in its body being misparsed.
func parseListDiagnostics(stderr string) ListDiagnostics {
	const marker = "DIAGNOSTICS: "
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, marker) {
			continue
		}
		payload := strings.TrimSpace(line[len(marker):])
		var out struct {
			RawCount         int      `json:"raw_count"`
			TypeKeysSeen     []string `json:"type_keys_seen"`
			NameMatchedCount int      `json:"name_matched_count"`
		}
		if err := json.Unmarshal([]byte(payload), &out); err != nil {
			return ListDiagnostics{}
		}
		return ListDiagnostics{
			RawCount:         out.RawCount,
			TypeKeysSeen:     out.TypeKeysSeen,
			NameMatchedCount: out.NameMatchedCount,
		}
	}
	return ListDiagnostics{}
}

// DownloadGPX runs `python <script> fetch <activityID> --output <tempdir>`,
// writes the credentials to stdin, reads the GPX file the script creates in
// the temp directory, and returns its bytes.  The temp directory is always
// removed before returning.
func (p *PythonGarminProvider) DownloadGPX(
	ctx context.Context,
	creds GarminCredentials,
	activityID string,
) ([]byte, error) {
	tmpDir, err := os.MkdirTemp("", "garmin-gpx-*")
	if err != nil {
		return nil, fmt.Errorf("garmin: failed to create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	stdout, stderr, err := p.run(ctx, creds,
		"fetch", activityID,
		"--output", tmpDir,
	)
	if err != nil {
		return nil, classifyError(ctx, err, stderr)
	}

	// The script prints the file path to stdout.
	gpxPath := strings.TrimSpace(stdout)
	if gpxPath == "" {
		return nil, fmt.Errorf("garmin: fetch command did not return a file path")
	}

	// Resolve relative paths against tmpDir.
	if !filepath.IsAbs(gpxPath) {
		gpxPath = filepath.Join(tmpDir, gpxPath)
	}

	// Guard against path traversal: reject any path that escapes tmpDir.
	if !strings.HasPrefix(filepath.Clean(gpxPath), filepath.Clean(tmpDir)) {
		return nil, fmt.Errorf("garmin: GPX path %q escapes temp directory", gpxPath)
	}

	data, err := os.ReadFile(gpxPath)
	if err != nil {
		return nil, fmt.Errorf("garmin: failed to read GPX file %q: %w", gpxPath, err)
	}

	return data, nil
}

// ValidateCredentials runs `python <script> validate`, writing the credentials
// to stdin.  A zero exit code is treated as success.  Stderr is inspected for
// known error patterns to return typed sentinel errors.
//
// NOTE: The `validate` subcommand will be added to the Python script in
// Task 12.
func (p *PythonGarminProvider) ValidateCredentials(
	ctx context.Context,
	creds GarminCredentials,
) error {
	_, stderr, err := p.run(ctx, creds, "validate")
	if err != nil {
		return classifyError(ctx, err, stderr)
	}
	return nil
}

// mfaStatusResponse is the JSON envelope returned by the validate-mfa
// subprocess on stdout.
type mfaStatusResponse struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

// makeTokenTempDir creates a temporary directory to hold decrypted Garmin
// tokens, with every symlink in its path already resolved.
//
// garminconnect >= 0.3.10 rejects a tokenstore whose path contains a symlink
// anywhere in its ancestry (a hardening measure against pre-planted symlinks
// redirecting token reads and writes). On macOS os.MkdirTemp("") lands under
// /var/folders/..., and /var is a symlink to /private/var, so the raw path is
// refused: token loads and dumps both fail, silently turning every Garmin call
// into a full SSO credential login. Linux containers are unaffected because
// /tmp is a real directory, but resolving unconditionally keeps dev and prod
// on the same path shape.
func makeTokenTempDir() (string, error) {
	dir, err := os.MkdirTemp("", "garmin-tokens-*")
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		// Fall back to the unresolved path rather than failing the sync: the
		// worst case is that garminconnect declines to cache tokens, which is
		// no worse than not having the directory at all.
		return dir, nil
	}
	return resolved, nil
}

// ValidateWithMFA starts an interactive validation that supports MFA.  It
// returns "ok" when the credentials are accepted without MFA, or "needs_mfa"
// when the subprocess is waiting for an MFA code (the session is stored for
// later completion via CompleteMFA).
func (p *PythonGarminProvider) ValidateWithMFA(
	ctx context.Context,
	userID int64,
	creds GarminCredentials,
) (string, error) {
	// Cancel any existing MFA session for this user.
	p.cancelMFASession(userID)

	// The token store starts empty: garminconnect prefers a cached token
	// over the password, so seeding it with the stored tokens would leave
	// the submitted password untested. New tokens reach the real store only
	// through promoteTokens, so a failed attempt leaves the old ones alone.
	tmpTokenDir, err := makeTokenTempDir()
	if err != nil {
		return "", fmt.Errorf("garmin: create temp token dir: %w", err)
	}
	cleanupTmpDir := true // deferred cleanup; set false when MFA session takes ownership
	defer func() {
		if cleanupTmpDir {
			os.RemoveAll(tmpTokenDir)
		}
	}()

	// ── Build and start the subprocess ──

	// Not CommandContext: on "needs_mfa" the subprocess must outlive this
	// call (and the request behind ctx) until CompleteMFA. ctx bounds only
	// the initial read below; the stale-session sweeper bounds the rest.
	cmdArgs := []string{p.scriptPath, "validate-mfa"}
	cmd := exec.Command("python3", cmdArgs...)
	cmd.WaitDelay = mfaWaitDelay

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return "", fmt.Errorf("garmin: create stdin pipe: %w", err)
	}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("garmin: create stdout pipe: %w", err)
	}

	session := &MFASession{
		cmd:     cmd,
		stdin:   stdinPipe,
		stdout:  bufio.NewScanner(stdoutPipe),
		created: time.Now(),
	}
	cmd.Stderr = &session.stderr

	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"PYTHONPATH=" + os.Getenv("PYTHONPATH"),
	}

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("garmin: start validate-mfa subprocess: %w", err)
	}

	// killAndWait is a helper for error paths after the subprocess has started.
	killAndWait := func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}

	// Write credentials JSON to stdin (do NOT close stdin yet).
	credsJSON, err := json.Marshal(stdinCreds{
		Email:      creds.Email,
		Password:   creds.Password,
		TokenStore: tmpTokenDir,
	})
	if err != nil {
		killAndWait()
		return "", fmt.Errorf("garmin: marshal credentials: %w", err)
	}

	if _, err := stdinPipe.Write(append(credsJSON, '\n')); err != nil {
		killAndWait()
		return "", fmt.Errorf("garmin: write credentials to stdin: %w", err)
	}

	// Read the first response line from stdout.
	if ok, reason := session.scanLine(ctx, p.mfaReadTimeout); !ok {
		_ = cmd.Wait()
		if reason != nil {
			return "", reason
		}
		// No "mfa" in this text: classifyError matches it as a keyword,
		// and only stderr should decide the class here.
		return "", classifyError(ctx, fmt.Errorf("garmin: validate subprocess exited without output"), session.stderr.String())
	}

	var resp mfaStatusResponse
	if err := json.Unmarshal(session.stdout.Bytes(), &resp); err != nil {
		killAndWait()
		return "", fmt.Errorf("garmin: parse validate-mfa response: %w", err)
	}

	switch resp.Status {
	case "ok":
		// Credentials valid, no MFA. Wait for process to exit.
		_ = cmd.Wait()

		if err := promoteTokens(p.encryptionKey, tmpTokenDir, creds.TokenStorePath); err != nil {
			return "", err
		}
		return "ok", nil

	case "needs_mfa":
		// MFA session takes ownership of tmpTokenDir — prevent deferred cleanup.
		cleanupTmpDir = false
		session.creds = creds
		session.tmpTokenDir = tmpTokenDir
		session.encryptionKey = p.encryptionKey
		p.mfaSessionsMu.Lock()
		if p.closed {
			p.mfaSessionsMu.Unlock()
			session.terminate()
			return "", fmt.Errorf("%w: provider is shutting down", ErrGarminUnavailable)
		}
		// A concurrent submit for the same user may have stored a session
		// since cancelMFASession above; it is superseded by this one.
		replaced := p.mfaSessions[userID]
		p.mfaSessions[userID] = session
		p.mfaSessionsMu.Unlock()
		if replaced != nil {
			replaced.terminate()
		}
		return "needs_mfa", nil

	case "error":
		killAndWait()
		return "", classifyError(ctx, fmt.Errorf("garmin: %s", resp.Message), session.stderr.String())

	default:
		killAndWait()
		return "", fmt.Errorf("garmin: unexpected validate-mfa status: %q", resp.Status)
	}
}

// CompleteMFA sends the MFA code to a previously started validate-mfa
// subprocess and, on success, returns the credentials that session was
// started with.
func (p *PythonGarminProvider) CompleteMFA(userID int64, code string) (GarminCredentials, error) {
	var none GarminCredentials
	p.mfaSessionsMu.Lock()
	session, ok := p.mfaSessions[userID]
	delete(p.mfaSessions, userID)
	p.mfaSessionsMu.Unlock()

	if !ok {
		return none, fmt.Errorf("garmin: no MFA session for user %d", userID)
	}

	defer os.RemoveAll(session.tmpTokenDir)

	// Write the MFA code to stdin and close it.
	mfaJSON, _ := json.Marshal(map[string]string{"mfa_code": code})
	_, writeErr := session.stdin.Write(append(mfaJSON, '\n'))
	_ = session.stdin.Close()

	if writeErr != nil {
		_ = session.cmd.Process.Kill()
		_ = session.cmd.Wait()
		return none, fmt.Errorf("garmin: write MFA code: %w", writeErr)
	}

	// Read the response.
	if ok, reason := session.scanLine(context.Background(), p.mfaReadTimeout); !ok {
		_ = session.cmd.Wait()
		if reason != nil {
			return none, reason
		}
		// No "mfa" in this text: classifyError matches it as a keyword,
		// and only stderr should decide the class here.
		return none, classifyError(
			context.TODO(),
			fmt.Errorf("garmin: validate subprocess exited without answering the code"),
			session.stderr.String(),
		)
	}

	var resp mfaStatusResponse
	if err := json.Unmarshal(session.stdout.Bytes(), &resp); err != nil {
		_ = session.cmd.Process.Kill()
		_ = session.cmd.Wait()
		return none, fmt.Errorf("garmin: parse MFA response: %w", err)
	}

	// Wait for the process to finish.
	_ = session.cmd.Wait()

	if resp.Status != "ok" {
		return none, classifyError(
			context.TODO(),
			fmt.Errorf("garmin: MFA verification failed: %s", resp.Message),
			session.stderr.String(),
		)
	}

	if err := promoteTokens(session.encryptionKey, session.tmpTokenDir, session.creds.TokenStorePath); err != nil {
		return none, err
	}
	return session.creds, nil
}

// cancelMFASession kills and cleans up any existing MFA session for the user.
func (p *PythonGarminProvider) cancelMFASession(userID int64) {
	p.mfaSessionsMu.Lock()
	session, ok := p.mfaSessions[userID]
	delete(p.mfaSessions, userID)
	p.mfaSessionsMu.Unlock()

	if ok {
		session.terminate()
	}
}

// HasMFASession reports whether an active MFA session exists for the user.
func (p *PythonGarminProvider) HasMFASession(userID int64) bool {
	p.mfaSessionsMu.Lock()
	defer p.mfaSessionsMu.Unlock()
	_, ok := p.mfaSessions[userID]
	return ok
}

// cleanupStaleMFASessions periodically kills MFA sessions that have been
// waiting for a code for too long (5 minutes).
func (p *PythonGarminProvider) cleanupStaleMFASessions() {
	const maxAge = 5 * time.Minute
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-p.stopCleanup:
			return
		case <-ticker.C:
			stale := map[int64]*MFASession{}
			p.mfaSessionsMu.Lock()
			for uid, s := range p.mfaSessions {
				if time.Since(s.created) > maxAge {
					stale[uid] = s
					delete(p.mfaSessions, uid)
				}
			}
			p.mfaSessionsMu.Unlock()

			for uid, s := range stale {
				slog.Info("garmin: cleaning up stale MFA session", "user_id", uid)
				s.terminate()
			}
		}
	}
}

// run executes `python <scriptPath> <args...>`, writes the credentials JSON to
// the subprocess stdin, and returns (stdout, stderr, error).
//
// When encryption is enabled and the credentials include a TokenStorePath, the
// method transparently decrypts any existing .enc token files to a temporary
// directory before the subprocess starts, and re-encrypts them afterwards
// (removing plaintext copies from the real tokenstore).
func (p *PythonGarminProvider) run(
	ctx context.Context,
	creds GarminCredentials,
	args ...string,
) (stdout, stderr string, err error) {
	// ── Token encryption: decrypt existing tokens to a temp dir ──

	tokenStoreForSubprocess := creds.TokenStorePath
	useEncryption := creds.TokenStorePath != "" && p.encryptionKey != nil

	var tmpTokenDir string
	if useEncryption {
		tmpTokenDir, err = makeTokenTempDir()
		if err != nil {
			return "", "", fmt.Errorf("garmin: create temp token dir: %w", err)
		}
		defer os.RemoveAll(tmpTokenDir)

		decryptTokenStore(p.encryptionKey, creds.TokenStorePath, tmpTokenDir)
		cleanupLegacyTokens(creds.TokenStorePath)
		tokenStoreForSubprocess = tmpTokenDir
	}

	// ── Build and run the subprocess ──

	cmdArgs := append([]string{p.scriptPath}, args...)
	cmd := exec.CommandContext(ctx, "python3", cmdArgs...)

	// Encode credentials as JSON and pipe them to stdin.
	credsJSON, err := json.Marshal(stdinCreds{
		Email:      creds.Email,
		Password:   creds.Password,
		TokenStore: tokenStoreForSubprocess,
	})
	if err != nil {
		return "", "", fmt.Errorf("garmin: failed to marshal credentials: %w", err)
	}
	cmd.Stdin = bytes.NewReader(credsJSON)

	// Restrict the subprocess environment to a minimal whitelist so that
	// server secrets (ENCRYPTION_KEY, INTERNAL_SECRET, DATABASE_URL, etc.)
	// present in the parent process are never visible to the Python script.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"PYTHONPATH=" + os.Getenv("PYTHONPATH"),
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	runErr := cmd.Run()

	// ── Token encryption: re-encrypt tokens from temp dir back to real tokenstore ──

	if useEncryption {
		encryptTokenStore(p.encryptionKey, tmpTokenDir, creds.TokenStorePath)
	}

	return stdoutBuf.String(), stderrBuf.String(), runErr
}

// tokenFileNames is the set of token files managed by garminconnect 0.3.x.
var tokenFileNames = []string{"garmin_tokens.json"}

// legacyTokenFileNames lists the old garth-era token files that should be
// cleaned up after the upgrade to garminconnect 0.3.x.
var legacyTokenFileNames = []string{"oauth1_token.json", "oauth2_token.json"}

// cleanupLegacyTokens removes old garth-era token files (both encrypted and
// plaintext) from the given directory.  This is idempotent and safe to call on
// every run.
func cleanupLegacyTokens(tokenStoreDir string) {
	for _, name := range legacyTokenFileNames {
		encPath := filepath.Join(tokenStoreDir, name+".enc")
		if err := os.Remove(encPath); err == nil {
			slog.Info("garmin: removed legacy token file", "file", encPath)
		}
		os.Remove(filepath.Join(tokenStoreDir, name))
	}
}

// decryptTokenStore decrypts .enc files from srcDir to dstDir as plaintext JSON.
// Missing or corrupted files are silently skipped — a fresh Garmin login will
// create new tokens.
func decryptTokenStore(key []byte, srcDir, dstDir string) {
	for _, name := range tokenFileNames {
		encPath := filepath.Join(srcDir, name+".enc")
		data, err := os.ReadFile(encPath)
		if err != nil {
			continue // no encrypted file yet
		}
		plaintext, err := crypto.Decrypt(data, key)
		if err != nil {
			slog.Warn("garmin: failed to decrypt token file, skipping",
				"file", encPath, "error", err)
			continue
		}
		if err := os.WriteFile(filepath.Join(dstDir, name), plaintext, 0600); err != nil {
			slog.Warn("garmin: failed to write decrypted token file",
				"file", name, "error", err)
		}
	}
}

// encryptTokenStore encrypts plaintext JSON files from srcDir and writes .enc
// files to dstDir.  It also removes plaintext copies from dstDir so that tokens
// are never stored unencrypted at rest.
func encryptTokenStore(key []byte, srcDir, dstDir string) {
	// Ensure the destination directory exists (first-time token creation).
	if err := os.MkdirAll(dstDir, 0700); err != nil {
		slog.Warn("garmin: failed to create token store dir",
			"dir", dstDir, "error", err)
		return
	}

	for _, name := range tokenFileNames {
		plainPath := filepath.Join(srcDir, name)
		data, err := os.ReadFile(plainPath)
		if err != nil {
			continue // token file not present in temp dir
		}
		encrypted, err := crypto.Encrypt(data, key)
		if err != nil {
			slog.Warn("garmin: failed to encrypt token file",
				"file", name, "error", err)
			continue
		}
		if err := writeFileAtomic(filepath.Join(dstDir, name+".enc"), encrypted); err != nil {
			slog.Warn("garmin: failed to write encrypted token file",
				"file", name+".enc", "error", err)
			continue
		}
		// Remove any plaintext copy from the real tokenstore.
		os.Remove(filepath.Join(dstDir, name))
	}
}

// promoteTokens moves the tokens of a successful interactive validation from
// srcDir into the real token store dstDir, encrypted when key is set. Unlike
// encryptTokenStore it fails loudly: the user must not be told the setup
// worked when nothing was stored. Errors wrap ErrGarminUnavailable, as the
// credentials themselves were accepted. An empty dstDir stores nothing.
func promoteTokens(key []byte, srcDir, dstDir string) error {
	if dstDir == "" {
		return nil
	}
	if err := os.MkdirAll(dstDir, 0700); err != nil {
		return fmt.Errorf("%w: create token store dir: %w", ErrGarminUnavailable, err)
	}

	for _, name := range tokenFileNames {
		data, err := os.ReadFile(filepath.Join(srcDir, name))
		if err != nil {
			return fmt.Errorf("%w: read new token file: %w", ErrGarminUnavailable, err)
		}
		target := filepath.Join(dstDir, name)
		if key != nil {
			if data, err = crypto.Encrypt(data, key); err != nil {
				return fmt.Errorf("%w: encrypt token file: %w", ErrGarminUnavailable, err)
			}
			target += ".enc"
		}
		if err := writeFileAtomic(target, data); err != nil {
			return fmt.Errorf("%w: store token file: %w", ErrGarminUnavailable, err)
		}
		if key != nil {
			// Never leave a plaintext copy next to the encrypted one.
			if err := os.Remove(filepath.Join(dstDir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("%w: remove plaintext token file: %w", ErrGarminUnavailable, err)
			}
		}
	}
	return nil
}

// writeFileAtomic writes data to path with mode 0600 through a temp file and
// a rename, so a crash mid-write cannot corrupt an existing file.
func writeFileAtomic(path string, data []byte) error {
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0600); err != nil {
		os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return nil
}

// classifyError maps subprocess errors and stderr messages to typed sentinel
// errors where possible. When the supplied context has been canceled, the
// returned error makes that explicit so callers can distinguish "we killed
// the subprocess" from "the OS killed the subprocess".
func classifyError(ctx context.Context, err error, stderr string) error {
	if err == nil {
		return nil
	}
	// The script's own verdict comes before the keyword checks: the same
	// stderr also carries the rate-limit text of the failed fallback. It stays
	// an "unavailable" error so that nothing disconnects a user on one night.
	if hasMarkerLine(stderr, "LOGIN_REJECTED: ") {
		return fmt.Errorf("%w: %w: %s", ErrGarminLoginRejected, ErrGarminUnavailable, stderr)
	}
	// Check both stderr and the error message for keywords.
	combined := strings.ToLower(stderr + " " + err.Error())

	if strings.Contains(combined, "mfa") ||
		strings.Contains(combined, "two-factor") ||
		strings.Contains(combined, "2fa") {
		return fmt.Errorf("%w: %s", ErrGarminMFARequired, stderr)
	}
	if strings.Contains(combined, "429") ||
		strings.Contains(combined, "rate limit") ||
		strings.Contains(combined, "too many") ||
		strings.Contains(combined, "strategies exhausted") ||
		strings.Contains(combined, "strategies rate limited") {
		// One strategy was rate limited, but a later one had the password
		// refused. Without a rate limit in the way, a refusal is an
		// ErrGarminAuth below; here it counts as a rejected night.
		if hasMarkerLine(stderr, "LOGIN_REFUSED: ") {
			return fmt.Errorf("%w: %w: %s", ErrGarminLoginRejected, ErrGarminUnavailable, stderr)
		}
		return fmt.Errorf("%w: %s", ErrGarminUnavailable, combined)
	}
	if strings.Contains(combined, "authentication") ||
		strings.Contains(combined, "invalid credentials") ||
		strings.Contains(combined, "invalid username or password") ||
		strings.Contains(combined, "login failed") ||
		strings.Contains(combined, "unauthorized") {
		return fmt.Errorf("%w: %s", ErrGarminAuth, stderr)
	}
	// If the parent context was canceled, the SIGKILL came from us via
	// exec.CommandContext; surface that distinctly.
	var ctxErr error
	if ctx != nil {
		ctxErr = ctx.Err()
	}
	if ctxErr != nil {
		if stderr != "" {
			return fmt.Errorf("garmin: subprocess error: %w (parent context: %v)\nstderr: %s", err, ctxErr, stderr)
		}
		return fmt.Errorf("garmin: subprocess error: %w (parent context: %v)", err, ctxErr)
	}
	if stderr != "" {
		return fmt.Errorf("garmin: subprocess error: %w\nstderr: %s", err, stderr)
	}
	// Subprocess died with no stderr and an alive parent context — note this
	// explicitly so the next occurrence is unambiguous.
	return fmt.Errorf("garmin: subprocess error: %w (no stderr, parent context still alive)", err)
}

// hasMarkerLine reports whether the script printed a line starting with marker.
// As in parseListDiagnostics, the marker must start a line, so a traceback that
// merely quotes it does not count.
func hasMarkerLine(stderr, marker string) bool {
	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), marker) {
			return true
		}
	}
	return false
}

// toStringID converts a JSON number (float64 or json.Number) or string to a
// plain string representation suitable for use as ProviderID.
func toStringID(v interface{}) (string, error) {
	switch val := v.(type) {
	case string:
		return val, nil
	case float64:
		// JSON numbers without a decimal component should be rendered without
		// a trailing ".0".
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10), nil
		}
		return strconv.FormatFloat(val, 'f', -1, 64), nil
	case json.Number:
		return val.String(), nil
	case nil:
		return "", fmt.Errorf("nil activity id")
	default:
		return fmt.Sprintf("%v", val), nil
	}
}
