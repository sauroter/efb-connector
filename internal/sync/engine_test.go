package sync

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"testing"
	"time"

	"efb-connector/internal/database"
	"efb-connector/internal/efb"
	"efb-connector/internal/garmin"
	"efb-connector/internal/i18n"
	"efb-connector/internal/rivermap"
)

// ──────────────────────────────────────────────
// Test helpers
// ──────────────────────────────────────────────

// testKey is a 32-byte AES key used in all tests.
var testKey = []byte("12345678901234567890123456789012")

// openTestDB opens an in-memory SQLite database with migrations applied.
func openTestDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.Open(":memory:", testKey)
	if err != nil {
		t.Fatalf("Open DB: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// mockGarminProvider implements garmin.GarminProvider for testing.
type mockGarminProvider struct {
	activities    []garmin.Activity
	diagnostics   garmin.ListDiagnostics
	listErr       error
	listPanic     bool              // when true, ListActivities panics (tests the worker recover boundary)
	onList        func()            // when set, runs inside ListActivities
	gpxData       map[string][]byte // activityID → GPX bytes
	downloadErr   map[string]error  // activityID → error
	validateErr   error
	lastListStart time.Time
	lastListEnd   time.Time
	lastListOpts  garmin.ListOptions
}

func (m *mockGarminProvider) ListActivities(_ context.Context, _ garmin.GarminCredentials, start, end time.Time, opts garmin.ListOptions) ([]garmin.Activity, garmin.ListDiagnostics, error) {
	m.lastListStart = start
	m.lastListEnd = end
	m.lastListOpts = opts
	if m.onList != nil {
		m.onList()
	}
	if m.listPanic {
		panic("mock garmin: simulated panic in ListActivities")
	}
	if m.listErr != nil {
		return nil, garmin.ListDiagnostics{}, m.listErr
	}
	return m.activities, m.diagnostics, nil
}

func (m *mockGarminProvider) ListActivitiesRaw(_ context.Context, _ garmin.GarminCredentials, _ int) ([]garmin.Activity, garmin.ListDiagnostics, error) {
	if m.listErr != nil {
		return nil, garmin.ListDiagnostics{}, m.listErr
	}
	return m.activities, m.diagnostics, nil
}

func (m *mockGarminProvider) DownloadGPX(_ context.Context, _ garmin.GarminCredentials, activityID string) ([]byte, error) {
	if m.downloadErr != nil {
		if err, ok := m.downloadErr[activityID]; ok {
			return nil, err
		}
	}
	if data, ok := m.gpxData[activityID]; ok {
		return data, nil
	}
	// Default GPX must contain at least one <trkpt> so the engine's
	// empty-track guard (introduced for the EFB "XML-Fehler" fix)
	// doesn't reclassify mock activities as no_track_points.
	return []byte(`<?xml version="1.0"?><gpx><trk><trkseg><trkpt lat="0" lon="0"/></trkseg></trk></gpx>`), nil
}

func (m *mockGarminProvider) ValidateCredentials(_ context.Context, _ garmin.GarminCredentials) error {
	return m.validateErr
}

func (m *mockGarminProvider) ValidateWithMFA(_ context.Context, _ int64, _ garmin.GarminCredentials) (string, error) {
	return "ok", m.validateErr
}

func (m *mockGarminProvider) CompleteMFA(_ int64, _ string) (garmin.GarminCredentials, error) {
	return garmin.GarminCredentials{}, nil
}

func (m *mockGarminProvider) HasMFASession(_ int64) bool {
	return false
}

// newMockEFBServer creates a test HTTP server simulating the EFB portal.
// It accepts login with username "efbuser" / password "efbpass".
// Uploads return "Datenbank gespeichert" on success.
func newMockEFBServer(t *testing.T) *httptest.Server {
	t.Helper()
	const sessionCookie = "mock-session"

	mux := http.NewServeMux()

	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseForm()
		user := r.FormValue("username")
		pass := r.FormValue("password")
		if user == "efbuser" && pass == "efbpass" {
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "1"})
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		// Bad credentials.
		http.Redirect(w, r, "/login", http.StatusFound)
	})

	mux.HandleFunc("/interpretation/usersmap", func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookie)
		hasSession := err == nil && cookie.Value == "1"

		switch r.Method {
		case http.MethodGet:
			if !hasSession {
				http.Redirect(w, r, "/login", http.StatusFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>usersmap</html>"))
		case http.MethodPost:
			if !hasSession {
				http.Error(w, "not authenticated", http.StatusForbidden)
				return
			}
			_ = r.ParseMultipartForm(10 << 20)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Datenbank gespeichert"))
		default:
			http.NotFound(w, r)
		}
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html>home</html>"))
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// newMockEFBServer5xx creates a server that returns 500 on upload.
func newMockEFBServer5xx(t *testing.T) *httptest.Server {
	t.Helper()
	const sessionCookie = "mock-session"

	mux := http.NewServeMux()

	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "1"})
		http.Redirect(w, r, "/", http.StatusFound)
	})

	mux.HandleFunc("/interpretation/usersmap", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>usersmap</html>"))
			return
		}
		_ = r.ParseMultipartForm(10 << 20)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// newMockEFBServerBadLogin creates a server that always rejects login.
func newMockEFBServerBadLogin(t *testing.T) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()

	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/login", http.StatusFound)
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// newMockEFBServerRateLimited serves the production-shape rate-limit
// banner directly at /login on POST (status 200, no redirect — final
// URL still ends in /login). Mirrors the in-the-wild behaviour that
// our login parser used to confuse with bad credentials.
func newMockEFBServerRateLimited(t *testing.T) *httptest.Server {
	t.Helper()
	const banner = `<br />
<div class="alert alert-danger" role="alert">Zugang zum eFB vorübergehend wegen zu häufiger Login Versuche gesperrt.</div>
<br />
`
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(banner))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// newMockEFBServerRateLimitedThenOK serves the rate-limit banner on the
// first /login POST and behaves normally afterwards. Used to verify the
// SyncUsers backoff-and-resume path.
func newMockEFBServerRateLimitedThenOK(t *testing.T) *httptest.Server {
	t.Helper()
	const sessionCookie = "mock-session"
	const banner = `<br />
<div class="alert alert-danger" role="alert">Zugang zum eFB vorübergehend wegen zu häufiger Login Versuche gesperrt.</div>
<br />
`
	var loginCount atomic.Int32

	mux := http.NewServeMux()

	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if loginCount.Add(1) == 1 {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(banner))
			return
		}
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "1"})
		http.Redirect(w, r, "/", http.StatusFound)
	})

	mux.HandleFunc("/interpretation/usersmap", func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookie)
		hasSession := err == nil && cookie.Value == "1"
		if r.Method == http.MethodGet {
			if !hasSession {
				http.Redirect(w, r, "/login", http.StatusFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>usersmap</html>"))
			return
		}
		if !hasSession {
			http.Error(w, "not authenticated", http.StatusForbidden)
			return
		}
		_ = r.ParseMultipartForm(10 << 20)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Datenbank gespeichert"))
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// newMockEFBServerPartialFailure creates a server that fails on the Nth upload.
func newMockEFBServerPartialFailure(t *testing.T, failOnUploadN int) *httptest.Server {
	t.Helper()
	const sessionCookie = "mock-session"
	var uploadCount atomic.Int32

	mux := http.NewServeMux()

	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "1"})
		http.Redirect(w, r, "/", http.StatusFound)
	})

	mux.HandleFunc("/interpretation/usersmap", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>usersmap</html>"))
			return
		}
		_ = r.ParseMultipartForm(10 << 20)
		n := int(uploadCount.Add(1))
		if n == failOnUploadN {
			// Simulate a non-5xx upload failure (e.g., missing success marker).
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Upload fehlgeschlagen"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Datenbank gespeichert"))
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// noSleep is a sleep function that does nothing, used in tests to avoid delays.
func noSleep(_, _ time.Duration) {}

// setupUser creates a user with both Garmin and EFB credentials in the DB.
func setupUser(t *testing.T, db *database.DB) *database.User {
	t.Helper()
	u, err := db.CreateUser(fmt.Sprintf("user-%d@example.com", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := db.SaveGarminCredentials(u.ID, "garmin@example.com", "garminpass"); err != nil {
		t.Fatalf("SaveGarminCredentials: %v", err)
	}
	if err := db.SaveEFBCredentials(u.ID, "efbuser", "efbpass"); err != nil {
		t.Fatalf("SaveEFBCredentials: %v", err)
	}
	return u
}

// makeActivities creates N test activities with sequential IDs.
func makeActivities(n int) []garmin.Activity {
	acts := make([]garmin.Activity, n)
	for i := range n {
		startTime := time.Now().Add(-time.Duration(i) * time.Hour)
		acts[i] = garmin.Activity{
			ProviderID:   fmt.Sprintf("act-%d", i+1),
			Name:         fmt.Sprintf("Paddling Session %d", i+1),
			Type:         "kayaking",
			Date:         startTime,
			StartTime:    startTime,
			DurationSecs: 3600,
			DistanceM:    5000,
		}
	}
	return acts
}

// newEngine creates a SyncEngine with noSleep for testing.
func newEngine(db *database.DB, gp garmin.GarminProvider, ec *efb.EFBClient) *SyncEngine {
	e := NewSyncEngine(db, gp, func() efb.EFBProvider { return ec }, discardLogger())
	e.sleepFunc = noSleep
	e.interUserPacing = 0
	e.rateLimitBackoff = 0
	return e
}

// discardLogger returns a logger that discards all output.
func discardLogger() *slog.Logger {
	return slog.Default()
}

// ──────────────────────────────────────────────
// Tests
// ──────────────────────────────────────────────

func TestSyncUser_HappyPath(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	gp := &mockGarminProvider{activities: makeActivities(3)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("SyncUser: %v", err)
	}

	run, err := db.GetSyncRun(runID)
	if err != nil {
		t.Fatalf("GetSyncRun: %v", err)
	}
	if run == nil {
		t.Fatal("expected sync run, got nil")
	}
	if run.Status != "completed" {
		t.Errorf("status = %q, want completed", run.Status)
	}
	if run.ActivitiesFound != 3 {
		t.Errorf("found = %d, want 3", run.ActivitiesFound)
	}
	if run.ActivitiesSynced != 3 {
		t.Errorf("synced = %d, want 3", run.ActivitiesSynced)
	}
	if run.ActivitiesSkipped != 0 {
		t.Errorf("skipped = %d, want 0", run.ActivitiesSkipped)
	}
	if run.ActivitiesFailed != 0 {
		t.Errorf("failed = %d, want 0", run.ActivitiesFailed)
	}

	// Verify activities are recorded as synced.
	for _, act := range gp.activities {
		synced, err := db.IsActivitySynced(user.ID, act.ProviderID)
		if err != nil {
			t.Fatalf("IsActivitySynced(%q): %v", act.ProviderID, err)
		}
		if !synced {
			t.Errorf("activity %q should be marked as synced", act.ProviderID)
		}
	}
}

func TestSyncUser_Idempotency(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	gp := &mockGarminProvider{activities: makeActivities(3)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	// First sync.
	runID1, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("first SyncUser: %v", err)
	}
	run1, _ := db.GetSyncRun(runID1)
	if run1.ActivitiesSynced != 3 {
		t.Fatalf("first run synced = %d, want 3", run1.ActivitiesSynced)
	}

	// Second sync: same activities, should all be skipped.
	runID2, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("second SyncUser: %v", err)
	}

	run2, _ := db.GetSyncRun(runID2)
	if run2.Status != "completed" {
		t.Errorf("status = %q, want completed", run2.Status)
	}
	if run2.ActivitiesSynced != 0 {
		t.Errorf("second run synced = %d, want 0", run2.ActivitiesSynced)
	}
	if run2.ActivitiesSkipped != 3 {
		t.Errorf("second run skipped = %d, want 3", run2.ActivitiesSkipped)
	}
}

func TestSyncUser_RetryLogic(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	// First sync: activity download fails.
	gp := &mockGarminProvider{
		activities: makeActivities(1),
		downloadErr: map[string]error{
			"act-1": fmt.Errorf("garmin: temporary network error"),
		},
	}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	runID1, _ := engine.SyncUser(context.Background(), user.ID, "manual")
	run1, _ := db.GetSyncRun(runID1)
	if run1.ActivitiesFailed != 1 {
		t.Fatalf("first run failed = %d, want 1", run1.ActivitiesFailed)
	}

	// Second sync: fix the download, activity should be retried.
	gp.downloadErr = nil
	runID2, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("second SyncUser: %v", err)
	}

	run2, _ := db.GetSyncRun(runID2)
	if run2.ActivitiesSynced != 1 {
		t.Errorf("second run synced = %d, want 1", run2.ActivitiesSynced)
	}
}

func TestSyncUser_RetryCapAt3(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	gp := &mockGarminProvider{
		activities: makeActivities(1),
		downloadErr: map[string]error{
			"act-1": fmt.Errorf("garmin: persistent error"),
		},
	}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	// Run sync 4 times with persistent failure.
	for i := range 4 {
		engine.SyncUser(context.Background(), user.ID, "manual")
		_ = i
	}

	// After 3 retries (initial + 3 retries => retry_count reaches 3),
	// the activity should be marked as permanent_failure and not retried.
	gp.downloadErr = nil // fix the error
	runID, _ := engine.SyncUser(context.Background(), user.ID, "manual")
	run, _ := db.GetSyncRun(runID)

	// The activity should not appear as something to sync (it is a permanent failure).
	// But it won't be "skipped" either since it's not status=success.
	// It should simply not be attempted.
	if run.ActivitiesSynced != 0 {
		t.Errorf("synced = %d, want 0 (permanent failure should not be retried)", run.ActivitiesSynced)
	}
}

func TestSyncUser_GarminAuthFailure(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	gp := &mockGarminProvider{
		listErr: garmin.ErrGarminAuth,
	}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err == nil {
		t.Fatal("expected error for garmin auth failure")
	}

	run, _ := db.GetSyncRun(runID)
	if run.Status != "failed" {
		t.Errorf("status = %q, want failed", run.Status)
	}

	// Verify garmin credentials are invalidated (user should no longer be syncable).
	users, _ := db.GetSyncableUsers()
	for _, u := range users {
		if u.ID == user.ID {
			t.Error("user should not be syncable after garmin auth failure")
		}
	}
}

func TestSyncUser_GarminMFARequired(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	gp := &mockGarminProvider{
		listErr: garmin.ErrGarminMFARequired,
	}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	_, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err == nil {
		t.Fatal("expected error for garmin MFA required")
	}

	// Verify garmin credentials are invalidated.
	users, _ := db.GetSyncableUsers()
	for _, u := range users {
		if u.ID == user.ID {
			t.Error("user should not be syncable after garmin MFA required")
		}
	}
}

func TestSyncUser_EFB5xx(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer5xx(t)

	gp := &mockGarminProvider{activities: makeActivities(3)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err == nil {
		t.Fatal("expected error for EFB 5xx")
	}
	if !strings.Contains(err.Error(), "server_error") {
		t.Errorf("error should mention server_error, got: %v", err)
	}

	run, _ := db.GetSyncRun(runID)
	if run.Status != "failed" {
		t.Errorf("status = %q, want failed", run.Status)
	}
	// First upload fails with 5xx, remaining 2 are marked failed too.
	if run.ActivitiesFailed != 3 {
		t.Errorf("failed = %d, want 3", run.ActivitiesFailed)
	}
	if run.ActivitiesSynced != 0 {
		t.Errorf("synced = %d, want 0", run.ActivitiesSynced)
	}
}

func TestSyncUser_EFBLoginFailure(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerBadLogin(t)

	gp := &mockGarminProvider{activities: makeActivities(2)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err == nil {
		t.Fatal("expected error for EFB login failure")
	}

	run, _ := db.GetSyncRun(runID)
	if run.Status != "failed" {
		t.Errorf("status = %q, want failed", run.Status)
	}

	// Verify EFB credentials are invalidated.
	users, _ := db.GetSyncableUsers()
	for _, u := range users {
		if u.ID == user.ID {
			t.Error("user should not be syncable after EFB login failure")
		}
	}
}

// Rate-limit MUST NOT trigger credential invalidation: the user's
// stored password is fine, EFB is just throttling our IP.
func TestSyncUser_EFBRateLimit_DoesNotInvalidate(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerRateLimited(t)

	gp := &mockGarminProvider{activities: makeActivities(2)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	_, err := engine.SyncUser(context.Background(), user.ID, "scheduled")
	if err == nil {
		t.Fatal("expected error from rate-limited login")
	}
	var rl *efb.LoginRateLimitedError
	if !errors.As(err, &rl) {
		t.Fatalf("error type = %T, want wrapped *efb.LoginRateLimitedError; err = %v", err, err)
	}

	// Credentials must remain valid — this is the core regression.
	efbValid, _ := db.GetEFBCredentialsValid(user.ID)
	if !efbValid {
		t.Error("EFB is_valid must remain 1 after a rate-limit response")
	}

	// User must still be in the syncable set so tonight's retry runs.
	users, _ := db.GetSyncableUsers()
	found := false
	for _, u := range users {
		if u.ID == user.ID {
			found = true
		}
	}
	if !found {
		t.Error("rate-limited user should remain in syncable users")
	}
}

// SyncUsers absorbs ONE rate-limit hit (sleep + resume) before
// cancelling. A second hit after the recovery sleep does cancel: the
// cooldown is then long enough that continuing would just extend it.
func TestSyncUsers_RateLimit_ShortCircuitsBulk(t *testing.T) {
	db := openTestDB(t)

	// Three users — each with their own creds.
	var users []database.User
	for i := 1; i <= 3; i++ {
		u, err := db.CreateUser(fmt.Sprintf("rl-user-%d@example.com", i))
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		if err := db.SaveGarminCredentials(u.ID, fmt.Sprintf("g%d@example.com", i), "gp"); err != nil {
			t.Fatalf("SaveGarminCredentials: %v", err)
		}
		if err := db.SaveEFBCredentials(u.ID, fmt.Sprintf("efbuser%d", i), "ep"); err != nil {
			t.Fatalf("SaveEFBCredentials: %v", err)
		}
		users = append(users, *u)
	}

	srv := newMockEFBServerRateLimited(t)

	gp := &mockGarminProvider{activities: makeActivities(1)}
	engine := NewSyncEngine(db, gp, func() efb.EFBProvider {
		return efb.NewEFBClient(srv.URL)
	}, discardLogger(), WithoutSleep())

	// Concurrency 1 mirrors production after this fix.
	_ = engine.SyncUsers(context.Background(), users, 1, nil)

	// User 1 hits rate-limit, the bulk loop sleeps (zero in tests) and
	// resumes; user 2 also rate-limits and that second strike triggers
	// the cancel. User 3 must NOT be attempted.
	var ran int
	for _, u := range users {
		hist, _ := db.GetSyncHistory(u.ID, 1)
		if len(hist) > 0 {
			ran++
		}
	}
	if ran != 2 {
		t.Errorf("expected exactly 2 users attempted (rate-limit then second-strike cancel), got %d", ran)
	}

	hist3, _ := db.GetSyncHistory(users[2].ID, 1)
	if len(hist3) != 0 {
		t.Errorf("user 3 must NOT be attempted after second-strike cancel; got %d sync_runs", len(hist3))
	}

	// And no user got their EFB creds invalidated.
	for _, u := range users {
		valid, _ := db.GetEFBCredentialsValid(u.ID)
		if !valid {
			t.Errorf("user %d EFB is_valid flipped to 0 — must not invalidate on rate-limit", u.ID)
		}
	}
}

// SyncUsers absorbs a rate-limit and finishes the run when EFB's
// cooldown lifts in time for the next user.
func TestSyncUsers_RateLimit_BackoffRecovery(t *testing.T) {
	db := openTestDB(t)

	var users []database.User
	for i := 1; i <= 3; i++ {
		u, err := db.CreateUser(fmt.Sprintf("rl-rec-user-%d@example.com", i))
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		if err := db.SaveGarminCredentials(u.ID, fmt.Sprintf("g%d@example.com", i), "gp"); err != nil {
			t.Fatalf("SaveGarminCredentials: %v", err)
		}
		if err := db.SaveEFBCredentials(u.ID, "efbuser", "efbpass"); err != nil {
			t.Fatalf("SaveEFBCredentials: %v", err)
		}
		users = append(users, *u)
	}

	srv := newMockEFBServerRateLimitedThenOK(t)

	gp := &mockGarminProvider{activities: makeActivities(1)}
	engine := NewSyncEngine(db, gp, func() efb.EFBProvider {
		return efb.NewEFBClient(srv.URL)
	}, discardLogger(), WithoutSleep())

	if err := engine.SyncUsers(context.Background(), users, 1, nil); err != nil {
		t.Fatalf("SyncUsers returned error after recovery: %v", err)
	}

	// All three users should have a sync_run row. User 1 failed
	// (rate-limited), users 2 and 3 succeeded.
	for i, u := range users {
		hist, _ := db.GetSyncHistory(u.ID, 1)
		if len(hist) == 0 {
			t.Fatalf("user %d (idx %d) has no sync_run row", u.ID, i)
		}
		switch i {
		case 0:
			if hist[0].Status != "failed" {
				t.Errorf("user 1 status = %q, want failed", hist[0].Status)
			}
		default:
			// completed if synced, no-op (no activities new) etc.
			if hist[0].Status == "failed" {
				t.Errorf("user %d (idx %d) marked failed after recovery; status=%q err=%q",
					u.ID, i, hist[0].Status, hist[0].ErrorMessage)
			}
		}
	}
}

// Trivial Option assertions — document the surface and guard against
// silent default drift.
func TestNewSyncEngine_WithInterUserPacing(t *testing.T) {
	db := openTestDB(t)
	e := NewSyncEngine(db, &mockGarminProvider{}, func() efb.EFBProvider { return nil },
		discardLogger(), WithInterUserPacing(42*time.Second))
	if e.interUserPacing != 42*time.Second {
		t.Errorf("interUserPacing = %v, want 42s", e.interUserPacing)
	}
}

func TestNewSyncEngine_WithRateLimitBackoff(t *testing.T) {
	db := openTestDB(t)
	e := NewSyncEngine(db, &mockGarminProvider{}, func() efb.EFBProvider { return nil },
		discardLogger(), WithRateLimitBackoff(7*time.Minute))
	if e.rateLimitBackoff != 7*time.Minute {
		t.Errorf("rateLimitBackoff = %v, want 7m", e.rateLimitBackoff)
	}
}

func TestNewSyncEngine_DefaultsAreNonZero(t *testing.T) {
	db := openTestDB(t)
	e := NewSyncEngine(db, &mockGarminProvider{}, func() efb.EFBProvider { return nil },
		discardLogger())
	if e.interUserPacing <= 0 {
		t.Errorf("default interUserPacing = %v; want > 0 to throttle bulk runs", e.interUserPacing)
	}
	if e.rateLimitBackoff <= 0 {
		t.Errorf("default rateLimitBackoff = %v; want > 0 so rate-limit recovery sleeps", e.rateLimitBackoff)
	}
}

// pacingDelay must return a value in [interUserPacing, interUserPacing*6/5)
// when pacing is configured, and exactly 0 when pacing is disabled. The
// jitter window is what keeps the bulk run off a perfectly regular clock.
func TestSyncEngine_pacingDelay(t *testing.T) {
	db := openTestDB(t)
	e := NewSyncEngine(db, &mockGarminProvider{}, func() efb.EFBProvider { return nil },
		discardLogger(), WithInterUserPacing(30*time.Second))
	for i := 0; i < 200; i++ {
		d := e.pacingDelay()
		if d < 30*time.Second || d >= 36*time.Second {
			t.Fatalf("pacingDelay() = %v; want in [30s, 36s)", d)
		}
	}

	e0 := NewSyncEngine(db, &mockGarminProvider{}, func() efb.EFBProvider { return nil },
		discardLogger(), WithInterUserPacing(0))
	if d := e0.pacingDelay(); d != 0 {
		t.Errorf("pacingDelay() with zero pacing = %v; want 0", d)
	}
}

// syncUserReportingLogin must report loggedIn=true whenever the EFB login
// endpoint was hit — including the case where every queued activity is then
// skipped as no_track_points (a post-login skip that makes found==skipped).
// This is the signal the bulk runner uses to gate inter-user pacing; a
// false-negative here would skip pacing right after a real login and risk the
// per-IP rate limit. A user with no new activities never logs in → false.
func TestSyncUserReportingLogin_LoginSignal(t *testing.T) {
	// GPX with no <trkpt> — HasTrackPoints returns false, so the upload loop
	// classifies it as no_track_points and increments skipped after login.
	pointlessGPX := []byte(`<?xml version="1.0"?><gpx></gpx>`)

	cases := []struct {
		name       string
		activities []garmin.Activity
		gpx        map[string][]byte
		wantLogin  bool
	}{
		{"no activities -> no login", nil, nil, false},
		{"activities with track points -> login", makeActivities(1), nil, true},
		{
			"all activities no track points -> login still happened",
			makeActivities(1),
			map[string][]byte{"act-1": pointlessGPX},
			true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestDB(t)
			user := setupUser(t, db)
			srv := newMockEFBServer(t)
			gp := &mockGarminProvider{activities: tc.activities, gpxData: tc.gpx}
			engine := newEngine(db, gp, efb.NewEFBClient(srv.URL))

			_, loggedIn, err := engine.syncUserReportingLogin(
				context.Background(), user.ID, "scheduled", SyncOptions{})
			if err != nil {
				t.Fatalf("syncUserReportingLogin: %v", err)
			}
			if loggedIn != tc.wantLogin {
				t.Errorf("loggedIn = %v; want %v", loggedIn, tc.wantLogin)
			}
		})
	}
}

// SyncUsers must NOT apply the inter-user pacing to users with no new
// activities (they never log into EFB). With a real 30s pacing configured but
// a short context, a run of no-activity users completes fully and quickly;
// before the fix the unconditional pacing would block on the first user until
// the context deadline, leaving most users unprocessed.
func TestSyncUsers_SkipsPacingForNoActivityUsers(t *testing.T) {
	db := openTestDB(t)

	var users []database.User
	for i := 1; i <= 4; i++ {
		u, err := db.CreateUser(fmt.Sprintf("noact-user-%d@example.com", i))
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		if err := db.SaveGarminCredentials(u.ID, fmt.Sprintf("g%d@example.com", i), "gp"); err != nil {
			t.Fatalf("SaveGarminCredentials: %v", err)
		}
		if err := db.SaveEFBCredentials(u.ID, "efbuser", "efbpass"); err != nil {
			t.Fatalf("SaveEFBCredentials: %v", err)
		}
		users = append(users, *u)
	}

	srv := newMockEFBServer(t)

	// Zero activities → each user returns from doSync before any EFB login.
	gp := &mockGarminProvider{activities: nil}
	engine := NewSyncEngine(db, gp, func() efb.EFBProvider {
		return efb.NewEFBClient(srv.URL)
	}, discardLogger(), WithInterUserPacing(30*time.Second))

	// Generous relative to four instant no-op syncs, but a tiny fraction of
	// even a single 30s pace — so the test fails fast if pacing is applied.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := engine.SyncUsers(ctx, users, 1, nil); err != nil {
		t.Fatalf("SyncUsers returned error (pacing likely applied, hit deadline): %v", err)
	}

	for i, u := range users {
		hist, _ := db.GetSyncHistory(u.ID, 1)
		if len(hist) == 0 {
			t.Fatalf("user %d (idx %d) has no sync_run — not processed before deadline", u.ID, i)
		}
	}
}

// A panic while syncing one user must be contained to that user: the worker
// must not crash the process (which would take down the whole nightly run and
// silently abandon every remaining user). The user is marked failed and the
// run continues.
func TestSyncUsers_RecoversFromPerUserPanic(t *testing.T) {
	db := openTestDB(t)

	var users []database.User
	for i := 1; i <= 2; i++ {
		u, err := db.CreateUser(fmt.Sprintf("panic-user-%d@example.com", i))
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		if err := db.SaveGarminCredentials(u.ID, fmt.Sprintf("g%d@example.com", i), "gp"); err != nil {
			t.Fatalf("SaveGarminCredentials: %v", err)
		}
		if err := db.SaveEFBCredentials(u.ID, "efbuser", "efbpass"); err != nil {
			t.Fatalf("SaveEFBCredentials: %v", err)
		}
		users = append(users, *u)
	}

	srv := newMockEFBServer(t)
	gp := &mockGarminProvider{listPanic: true}
	engine := NewSyncEngine(db, gp, func() efb.EFBProvider {
		return efb.NewEFBClient(srv.URL)
	}, discardLogger())

	var results []UserSyncResult
	onProgress := func(r UserSyncResult) { results = append(results, r) } // single worker → sequential, no race

	// If the recover boundary is missing, the worker goroutine's panic crashes
	// the whole test binary here. Reaching the assertions proves containment.
	if err := engine.SyncUsers(context.Background(), users, 1, onProgress); err != nil {
		t.Fatalf("SyncUsers returned error: %v", err)
	}

	if len(results) != 2 {
		t.Fatalf("got %d progress results, want 2 (both users processed despite panics)", len(results))
	}
	for _, r := range results {
		if r.Status != "failed" {
			t.Errorf("user %d status = %q, want failed (panic should mark the user failed)", r.UserID, r.Status)
		}
		if r.Error == "" {
			t.Errorf("user %d error is empty, want a panic message", r.UserID)
		}
	}
}

// Stuck is_valid=0 from a past transient failure must self-heal once auth succeeds again.
func TestSyncUser_RevalidatesStuckCredentialsOnSuccess(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	if err := db.InvalidateGarminCredentials(user.ID, "stale transient"); err != nil {
		t.Fatalf("InvalidateGarminCredentials: %v", err)
	}
	if err := db.InvalidateEFBCredentials(user.ID, "stale transient"); err != nil {
		t.Fatalf("InvalidateEFBCredentials: %v", err)
	}

	gp := &mockGarminProvider{activities: makeActivities(2)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	if _, err := engine.SyncUser(context.Background(), user.ID, "scheduled"); err != nil {
		t.Fatalf("SyncUser: %v", err)
	}

	garminValid, _ := db.GetGarminCredentialsValid(user.ID)
	efbValid, _ := db.GetEFBCredentialsValid(user.ID)
	if !garminValid {
		t.Error("expected garmin is_valid=1 after successful sync")
	}
	if !efbValid {
		t.Error("expected efb is_valid=1 after successful sync")
	}

	// And the user is back in the syncable set for the next nightly run.
	users, _ := db.GetSyncableUsers()
	found := false
	for _, u := range users {
		if u.ID == user.ID {
			found = true
		}
	}
	if !found {
		t.Error("revalidated user should reappear in syncable users")
	}
}

// EFB-down must not block Garmin-side self-heal: the half that authenticated
// gets credited so the next nightly run can retry only the broken side.
func TestSyncUser_RevalidatesGarminEvenWhenEFBFails(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerBadLogin(t)

	_ = db.InvalidateGarminCredentials(user.ID, "stale transient")
	_ = db.InvalidateEFBCredentials(user.ID, "stale transient")

	gp := &mockGarminProvider{activities: makeActivities(1)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	if _, err := engine.SyncUser(context.Background(), user.ID, "scheduled"); err == nil {
		t.Fatal("expected error from EFB login failure")
	}

	garminValid, _ := db.GetGarminCredentialsValid(user.ID)
	efbValid, _ := db.GetEFBCredentialsValid(user.ID)
	if !garminValid {
		t.Error("expected garmin is_valid=1 (ListActivities succeeded)")
	}
	if efbValid {
		t.Error("expected efb is_valid=0 (login still failing)")
	}
}

func TestSyncUser_NoNewActivities(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	gp := &mockGarminProvider{activities: nil}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("SyncUser: %v", err)
	}

	run, _ := db.GetSyncRun(runID)
	if run.Status != "completed" {
		t.Errorf("status = %q, want completed", run.Status)
	}
	if run.ActivitiesFound != 0 {
		t.Errorf("found = %d, want 0", run.ActivitiesFound)
	}
}

func TestSyncUser_MixedResults(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	// Second upload fails (non-5xx).
	srv := newMockEFBServerPartialFailure(t, 2)

	gp := &mockGarminProvider{activities: makeActivities(3)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	// err should be nil since the sync partially succeeded (no fatal error).
	if err != nil {
		t.Fatalf("SyncUser: %v", err)
	}

	run, _ := db.GetSyncRun(runID)
	if run.Status != "partial" {
		t.Errorf("status = %q, want partial", run.Status)
	}
	if run.ActivitiesSynced != 2 {
		t.Errorf("synced = %d, want 2", run.ActivitiesSynced)
	}
	if run.ActivitiesFailed != 1 {
		t.Errorf("failed = %d, want 1", run.ActivitiesFailed)
	}
}

func TestSyncUser_GPXDownloadFailure(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	gp := &mockGarminProvider{
		activities: makeActivities(3),
		downloadErr: map[string]error{
			"act-2": fmt.Errorf("garmin: download failed"),
		},
	}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("SyncUser: %v", err)
	}

	run, _ := db.GetSyncRun(runID)
	if run.Status != "partial" {
		t.Errorf("status = %q, want partial", run.Status)
	}
	if run.ActivitiesSynced != 2 {
		t.Errorf("synced = %d, want 2", run.ActivitiesSynced)
	}
	if run.ActivitiesFailed != 1 {
		t.Errorf("failed = %d, want 1", run.ActivitiesFailed)
	}
}

func TestSyncAllUsers(t *testing.T) {
	db := openTestDB(t)
	srv := newMockEFBServer(t)

	// Create two syncable users.
	u1 := setupUser(t, db)
	u2 := setupUser(t, db)

	gp := &mockGarminProvider{activities: makeActivities(2)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	err := engine.SyncAllUsers(context.Background())
	if err != nil {
		t.Fatalf("SyncAllUsers: %v", err)
	}

	// Verify both users got synced.
	for _, uid := range []int64{u1.ID, u2.ID} {
		history, err := db.GetSyncHistory(uid, 1)
		if err != nil {
			t.Fatalf("GetSyncHistory(%d): %v", uid, err)
		}
		if len(history) != 1 {
			t.Errorf("user %d: expected 1 sync run, got %d", uid, len(history))
			continue
		}
		if history[0].Status != "completed" {
			t.Errorf("user %d: status = %q, want completed", uid, history[0].Status)
		}
		if history[0].ActivitiesSynced != 2 {
			t.Errorf("user %d: synced = %d, want 2", uid, history[0].ActivitiesSynced)
		}
	}
}

func TestSyncAllUsers_ContextCancelled(t *testing.T) {
	db := openTestDB(t)
	srv := newMockEFBServer(t)

	// Create users but cancel context immediately.
	_ = setupUser(t, db)
	_ = setupUser(t, db)

	gp := &mockGarminProvider{activities: makeActivities(1)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := engine.SyncAllUsers(ctx)
	if err == nil {
		t.Fatal("expected error for cancelled context")
	}
}

// TestSyncAllUsersProgress_ConcurrentSessionIsolation is a regression test for
// a bug where a single shared EFBClient (with one cookie jar) was used by all
// concurrent sync workers. When Worker A logged in as UserA and Worker B logged
// in as UserB, the second Login overwrote the shared cookie jar, causing
// Worker A's uploads to use UserB's session (and vice versa). The fix creates a
// fresh EFBClient per user sync via the newEFBSession factory.
func TestSyncAllUsersProgress_ConcurrentSessionIsolation(t *testing.T) {
	// EFB server that stores the username in the session cookie and tracks
	// which session performed each upload.
	var mu stdsync.Mutex
	uploadsByUser := map[string]int{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login" && r.Method == http.MethodPost:
			_ = r.ParseForm()
			username := r.FormValue("username")
			http.SetCookie(w, &http.Cookie{Name: "efb_session", Value: username})
			http.Redirect(w, r, "/", http.StatusFound)

		case r.URL.Path == "/interpretation/usersmap" && r.Method == http.MethodPost:
			cookie, err := r.Cookie("efb_session")
			if err != nil || cookie.Value == "" {
				// No session → return login page.
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<html><title>eFB</title>Benutzername hier eingeben</html>`))
				return
			}
			mu.Lock()
			uploadsByUser[cookie.Value]++
			mu.Unlock()
			_ = r.ParseMultipartForm(10 << 20)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Datenbank gespeichert"))

		case r.URL.Path == "/interpretation/usersmap" && r.Method == http.MethodGet:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>usersmap</html>"))

		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>home</html>"))
		}
	}))
	t.Cleanup(srv.Close)

	db := openTestDB(t)

	// Two users with DIFFERENT EFB credentials so we can distinguish sessions.
	u1, err := db.CreateUser("user1-iso@example.com")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := db.SaveGarminCredentials(u1.ID, "g1@example.com", "gp1"); err != nil {
		t.Fatalf("SaveGarminCredentials: %v", err)
	}
	if err := db.SaveEFBCredentials(u1.ID, "efbuser1", "ep1"); err != nil {
		t.Fatalf("SaveEFBCredentials: %v", err)
	}

	u2, err := db.CreateUser("user2-iso@example.com")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := db.SaveGarminCredentials(u2.ID, "g2@example.com", "gp2"); err != nil {
		t.Fatalf("SaveGarminCredentials: %v", err)
	}
	if err := db.SaveEFBCredentials(u2.ID, "efbuser2", "ep2"); err != nil {
		t.Fatalf("SaveEFBCredentials: %v", err)
	}

	gp := &mockGarminProvider{activities: makeActivities(2)}

	// Factory creates a fresh EFBClient per user sync — the fix under test.
	engine := NewSyncEngine(db, gp, func() efb.EFBProvider {
		return efb.NewEFBClient(srv.URL)
	}, discardLogger())
	engine.sleepFunc = noSleep
	engine.interUserPacing = 0

	// Run with 2 concurrent workers (the configuration that triggered the bug).
	err = engine.SyncAllUsersProgress(context.Background(), 2, nil)
	if err != nil {
		t.Fatalf("SyncAllUsersProgress: %v", err)
	}

	// Both users must complete successfully.
	for _, uid := range []int64{u1.ID, u2.ID} {
		history, err := db.GetSyncHistory(uid, 1)
		if err != nil {
			t.Fatalf("GetSyncHistory(%d): %v", uid, err)
		}
		if len(history) != 1 {
			t.Errorf("user %d: expected 1 sync run, got %d", uid, len(history))
			continue
		}
		if history[0].Status != "completed" {
			t.Errorf("user %d: status = %q, want completed", uid, history[0].Status)
		}
		if history[0].ActivitiesSynced != 2 {
			t.Errorf("user %d: synced = %d, want 2", uid, history[0].ActivitiesSynced)
		}
	}

	// Verify each user's uploads used their OWN session, not someone else's.
	// With the old shared-client bug, one user's uploads would appear under
	// the other user's session cookie.
	mu.Lock()
	defer mu.Unlock()
	if uploadsByUser["efbuser1"] != 2 {
		t.Errorf("efbuser1: expected 2 uploads via own session, got %d", uploadsByUser["efbuser1"])
	}
	if uploadsByUser["efbuser2"] != 2 {
		t.Errorf("efbuser2: expected 2 uploads via own session, got %d", uploadsByUser["efbuser2"])
	}
	// No uploads should have gone through an unknown or swapped session.
	total := 0
	for _, count := range uploadsByUser {
		total += count
	}
	if total != 4 {
		t.Errorf("total uploads = %d, want 4 (2 per user)", total)
	}
}

func TestSyncUser_UserNotFound(t *testing.T) {
	db := openTestDB(t)
	srv := newMockEFBServer(t)

	gp := &mockGarminProvider{}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	_, err := engine.SyncUser(context.Background(), 99999, "manual")
	if err == nil {
		t.Fatal("expected error for non-existent user")
	}
}

func TestSyncUserWithOptions_CustomRange(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	gp := &mockGarminProvider{activities: makeActivities(2)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	start := time.Date(2025, 1, 10, 0, 0, 0, 0, time.UTC)
	end := time.Date(2025, 1, 20, 0, 0, 0, 0, time.UTC)

	runID, err := engine.SyncUserWithOptions(context.Background(), user.ID, "manual_custom", SyncOptions{
		Start: start,
		End:   end,
	})
	if err != nil {
		t.Fatalf("SyncUserWithOptions: %v", err)
	}

	run, _ := db.GetSyncRun(runID)
	if run.Status != "completed" {
		t.Errorf("status = %q, want completed", run.Status)
	}

	// Verify the custom range was passed to the Garmin provider.
	if !gp.lastListStart.Equal(start) {
		t.Errorf("ListActivities start = %v, want %v", gp.lastListStart, start)
	}
	if !gp.lastListEnd.Equal(end) {
		t.Errorf("ListActivities end = %v, want %v", gp.lastListEnd, end)
	}
}

func TestSyncUserWithOptions_DefaultFallback(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	gp := &mockGarminProvider{activities: nil}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	before := time.Now()
	_, err := engine.SyncUserWithOptions(context.Background(), user.ID, "manual", SyncOptions{})
	if err != nil {
		t.Fatalf("SyncUserWithOptions: %v", err)
	}

	// Default SyncDays is 3. The start should be ~3 days before now.
	expectedStart := before.AddDate(0, 0, -user.SyncDays)
	diff := gp.lastListStart.Sub(expectedStart)
	if diff < -time.Second || diff > time.Second {
		t.Errorf("ListActivities start = %v, expected ~%v (diff=%v)", gp.lastListStart, expectedStart, diff)
	}
}

func TestSyncUserWithOptions_InvalidRange(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	gp := &mockGarminProvider{}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	// Start after end.
	_, err := engine.SyncUserWithOptions(context.Background(), user.ID, "manual_custom", SyncOptions{
		Start: time.Date(2025, 3, 15, 0, 0, 0, 0, time.UTC),
		End:   time.Date(2025, 3, 10, 0, 0, 0, 0, time.UTC),
	})
	if err == nil {
		t.Fatal("expected error for start > end")
	}
	if !errors.Is(err, ErrInvalidDateRange) {
		t.Errorf("error = %v, want ErrInvalidDateRange", err)
	}
}

func TestSyncUserWithOptions_RangeTooLarge(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	gp := &mockGarminProvider{}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	// Range of ~400 days exceeds the 365-day limit.
	_, err := engine.SyncUserWithOptions(context.Background(), user.ID, "manual_custom", SyncOptions{
		Start: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
		End:   time.Date(2025, 2, 5, 0, 0, 0, 0, time.UTC),
	})
	if err == nil {
		t.Fatal("expected error for range > 365 days")
	}
	if !errors.Is(err, ErrInvalidDateRange) {
		t.Errorf("error = %v, want ErrInvalidDateRange", err)
	}
}

// ──────────────────────────────────────────────
// Mock EFB provider for trip-creation tests
// ──────────────────────────────────────────────

// mockEFBProvider implements efb.EFBProvider with controllable behaviour.
type mockEFBProvider struct {
	loginErr        error
	uploadErr       error
	findTrackResult string
	findTrackErr    error
	createTripErr   error

	// Call tracking.
	findTrackCalled    bool
	findTrackFilename  string
	createTripCalled   bool
	createTripTrackID  string
	createTripStart    time.Time
	createTripDuration float64
	lastEnrichment     *efb.TripEnrichment
	uploadCount        int
	loginCount         int
}

func (m *mockEFBProvider) Login(_ context.Context, _, _ string) error {
	m.loginCount++
	return m.loginErr
}

func (m *mockEFBProvider) Upload(_ context.Context, _ []byte, _ string) error {
	m.uploadCount++
	return m.uploadErr
}

func (m *mockEFBProvider) ValidateCredentials(_ context.Context, _, _ string) error {
	return nil
}

func (m *mockEFBProvider) FindUnassociatedTrack(_ context.Context, gpxFilename string) (string, error) {
	m.findTrackCalled = true
	m.findTrackFilename = gpxFilename
	return m.findTrackResult, m.findTrackErr
}

func (m *mockEFBProvider) CreateTripFromTrack(_ context.Context, trackID string, startTime time.Time, durationSecs float64, enrichment *efb.TripEnrichment) error {
	m.createTripCalled = true
	m.createTripTrackID = trackID
	m.createTripStart = startTime
	m.createTripDuration = durationSecs
	m.lastEnrichment = enrichment
	return m.createTripErr
}

func (m *mockEFBProvider) CheckConsentGate(_ context.Context) (bool, error) {
	return false, nil
}

// newEngineWithProvider creates a SyncEngine with a custom EFB provider and noSleep.
// The provider is wrapped in a factory that returns the same instance, which is
// safe because tests run single-worker (sequential).
func newEngineWithProvider(db *database.DB, gp garmin.GarminProvider, ep efb.EFBProvider) *SyncEngine {
	e := NewSyncEngine(db, gp, func() efb.EFBProvider { return ep }, discardLogger())
	e.sleepFunc = noSleep
	return e
}

// ──────────────────────────────────────────────
// Auto-create trip tests
// ──────────────────────────────────────────────

func TestSync_AutoCreateTrips_Enabled(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)

	// Enable auto-create trips for this user.
	if err := db.UpdateAutoCreateTrips(user.ID, true); err != nil {
		t.Fatalf("UpdateAutoCreateTrips: %v", err)
	}

	mockEFB := &mockEFBProvider{
		findTrackResult: "track-123",
	}
	gp := &mockGarminProvider{activities: makeActivities(1)}
	engine := newEngineWithProvider(db, gp, mockEFB)

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("SyncUser: %v", err)
	}

	run, err := db.GetSyncRun(runID)
	if err != nil {
		t.Fatalf("GetSyncRun: %v", err)
	}
	if run.ActivitiesSynced != 1 {
		t.Errorf("synced = %d, want 1", run.ActivitiesSynced)
	}
	if run.TripsCreated != 1 {
		t.Errorf("trips_created = %d, want 1", run.TripsCreated)
	}

	// Verify FindUnassociatedTrack was called with the correct filename.
	if !mockEFB.findTrackCalled {
		t.Error("expected FindUnassociatedTrack to be called")
	}
	expectedFilename := "garmin_act-1.gpx"
	if mockEFB.findTrackFilename != expectedFilename {
		t.Errorf("FindUnassociatedTrack filename = %q, want %q", mockEFB.findTrackFilename, expectedFilename)
	}

	// Verify CreateTripFromTrack was called with the correct track ID.
	if !mockEFB.createTripCalled {
		t.Error("expected CreateTripFromTrack to be called")
	}
	if mockEFB.createTripTrackID != "track-123" {
		t.Errorf("CreateTripFromTrack trackID = %q, want %q", mockEFB.createTripTrackID, "track-123")
	}
}

func TestSync_AutoCreateTrips_Disabled(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	// CreateUser sets auto_create_trips = 1 (recommended onboarding default,
	// see migration 0010); flip it off explicitly for this test.
	if err := db.UpdateAutoCreateTrips(user.ID, false); err != nil {
		t.Fatalf("UpdateAutoCreateTrips(false): %v", err)
	}

	mockEFB := &mockEFBProvider{
		findTrackResult: "track-123",
	}
	gp := &mockGarminProvider{activities: makeActivities(1)}
	engine := newEngineWithProvider(db, gp, mockEFB)

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("SyncUser: %v", err)
	}

	run, err := db.GetSyncRun(runID)
	if err != nil {
		t.Fatalf("GetSyncRun: %v", err)
	}
	if run.ActivitiesSynced != 1 {
		t.Errorf("synced = %d, want 1", run.ActivitiesSynced)
	}
	if run.TripsCreated != 0 {
		t.Errorf("trips_created = %d, want 0", run.TripsCreated)
	}

	// Verify FindUnassociatedTrack was NOT called.
	if mockEFB.findTrackCalled {
		t.Error("expected FindUnassociatedTrack NOT to be called when AutoCreateTrips is disabled")
	}
	if mockEFB.createTripCalled {
		t.Error("expected CreateTripFromTrack NOT to be called when AutoCreateTrips is disabled")
	}
}

func TestSync_TripCreationFailure_DoesNotFailSync(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)

	// Enable auto-create trips.
	if err := db.UpdateAutoCreateTrips(user.ID, true); err != nil {
		t.Fatalf("UpdateAutoCreateTrips: %v", err)
	}

	mockEFB := &mockEFBProvider{
		findTrackResult: "track-456",
		createTripErr:   fmt.Errorf("efb: trip form submission failed"),
	}
	gp := &mockGarminProvider{activities: makeActivities(2)}
	engine := newEngineWithProvider(db, gp, mockEFB)

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("SyncUser: %v (trip creation failure should not fail sync)", err)
	}

	run, err := db.GetSyncRun(runID)
	if err != nil {
		t.Fatalf("GetSyncRun: %v", err)
	}

	// Both activities should be reported as successfully synced (uploaded),
	// even though trip creation failed.
	if run.Status != "completed" {
		t.Errorf("status = %q, want completed", run.Status)
	}
	if run.ActivitiesSynced != 2 {
		t.Errorf("synced = %d, want 2", run.ActivitiesSynced)
	}
	if run.ActivitiesFailed != 0 {
		t.Errorf("failed = %d, want 0", run.ActivitiesFailed)
	}

	// Verify trip creation was attempted.
	if !mockEFB.createTripCalled {
		t.Error("expected CreateTripFromTrack to be called")
	}
}

// An activity whose upload failed is retried on later runs even after it has
// left the Garmin window — it then reaches the engine from synced_activities,
// not from the Garmin list. That retry must still get a trip: the start time,
// duration and coordinates have to come from what was recorded at the failure.
// Before they were persisted, such a retry uploaded the track and reported
// success while silently skipping trip creation, and success is final, so the
// track was never looked at again.
func TestSync_OffWindowRetryCreatesTrip(t *testing.T) {
	// Both ways the first attempt can fail record through different DB
	// writes: a Garmin download error via RecordActivityWithMeta, an EFB
	// silent rejection via RecordActivityWithResponse.
	tests := []struct {
		name        string
		downloadErr error
		uploadErr   error
	}{
		{name: "garmin download failed", downloadErr: fmt.Errorf("garmin: temporary network error")},
		{name: "efb rejected upload", uploadErr: &efb.UploadRejectedError{StatusCode: 200, BodySize: 10, BodyExcerpt: "<html/>"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestDB(t)
			user := setupUser(t, db)
			if err := db.UpdateAutoCreateTrips(user.ID, true); err != nil {
				t.Fatalf("UpdateAutoCreateTrips: %v", err)
			}

			start := time.Date(2026, 3, 2, 9, 15, 0, 0, time.UTC)
			gp := &mockGarminProvider{
				activities: []garmin.Activity{{
					ProviderID:   "act-1",
					Name:         "Paddling Session 1",
					Type:         "kayaking",
					Date:         start,
					StartTime:    start,
					DurationSecs: 5400,
					StartLat:     47.58,
					StartLng:     12.70,
					EndLat:       47.60,
					EndLng:       12.71,
				}},
			}
			if tc.downloadErr != nil {
				gp.downloadErr = map[string]error{"act-1": tc.downloadErr}
			}
			mockEFB := &mockEFBProvider{findTrackResult: "track-789", uploadErr: tc.uploadErr}
			engine := newEngineWithProvider(db, gp, mockEFB)

			runID1, _ := engine.SyncUser(context.Background(), user.ID, "manual")
			if run1, _ := db.GetSyncRun(runID1); run1.ActivitiesFailed != 1 {
				t.Fatalf("first run failed = %d, want 1", run1.ActivitiesFailed)
			}

			// The activity is no longer in the Garmin window; only the retry
			// path can bring it back.
			gp.activities = nil
			gp.downloadErr = nil
			mockEFB.uploadErr = nil
			mockEFB.createTripCalled = false
			runID2, err := engine.SyncUser(context.Background(), user.ID, "manual")
			if err != nil {
				t.Fatalf("second SyncUser: %v", err)
			}

			run2, _ := db.GetSyncRun(runID2)
			if run2.ActivitiesSynced != 1 {
				t.Fatalf("second run synced = %d, want 1", run2.ActivitiesSynced)
			}
			if run2.TripsCreated != 1 {
				t.Errorf("second run trips_created = %d, want 1", run2.TripsCreated)
			}
			if !mockEFB.createTripStart.Equal(start) {
				t.Errorf("trip start = %v, want %v", mockEFB.createTripStart, start)
			}
			if mockEFB.createTripDuration != 5400 {
				t.Errorf("trip duration = %v, want 5400", mockEFB.createTripDuration)
			}
		})
	}
}

// A failed row recorded before trip metadata was persisted still retries and
// uploads, but has no start time to build a trip from — so no trip is
// attempted (rather than one with a zero date).
func TestSync_OffWindowRetryWithoutTripMeta(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	if err := db.UpdateAutoCreateTrips(user.ID, true); err != nil {
		t.Fatalf("UpdateAutoCreateTrips: %v", err)
	}
	if err := db.RecordActivity(user.ID, "act-1", "Paddling Session 1", "kayaking", "2026-03-02", "failed", "earlier error"); err != nil {
		t.Fatalf("RecordActivity: %v", err)
	}

	gp := &mockGarminProvider{}
	mockEFB := &mockEFBProvider{findTrackResult: "track-789"}
	engine := newEngineWithProvider(db, gp, mockEFB)

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("SyncUser: %v", err)
	}
	run, _ := db.GetSyncRun(runID)
	if run.ActivitiesSynced != 1 {
		t.Errorf("synced = %d, want 1", run.ActivitiesSynced)
	}
	if run.TripsCreated != 0 {
		t.Errorf("trips_created = %d, want 0", run.TripsCreated)
	}
	if mockEFB.findTrackCalled || mockEFB.createTripCalled {
		t.Error("expected no trip-creation attempt without a start time")
	}
}

func TestSync_RivermapEnrichment(t *testing.T) {
	// Set up a mock Rivermap server that returns two sections on the same
	// river matching the test activity's start/end coordinates, plus gauge readings.
	mux := http.NewServeMux()

	// Sections endpoint: return two sections near the test activity coords.
	type sectionJSON struct {
		ID          string            `json:"id"`
		River       map[string]string `json:"river"`
		SectionName map[string]struct {
			From          string `json:"from"`
			To            string `json:"to"`
			FormattedName string `json:"formattedName"`
		} `json:"sectionName"`
		Grade         string     `json:"grade"`
		SpotGrades    []string   `json:"spotGrades"`
		PutInLatLng   [2]float64 `json:"putInLatLng"`
		TakeOutLatLng [2]float64 `json:"takeOutLatLng"`
		Calibration   *struct {
			StationID string  `json:"stationId"`
			Unit      string  `json:"unit"`
			LW        float64 `json:"lw"`
			MW        float64 `json:"mw"`
			HW        float64 `json:"hw"`
		} `json:"calibration"`
	}

	sectionsResp := struct {
		Sections []sectionJSON `json:"sections"`
	}{
		Sections: []sectionJSON{
			{
				ID:    "test-sec-1",
				River: map[string]string{"de": "Saalach", "en": "Saalach"},
				SectionName: map[string]struct {
					From          string `json:"from"`
					To            string `json:"to"`
					FormattedName string `json:"formattedName"`
				}{
					"de": {From: "Lofer", To: "Scheffsnoth"},
				},
				Grade:      "III-IV",
				SpotGrades: []string{"V"},
				// Coordinates in micro-degrees (value * 1e6).
				// 47.58 => 47580000, 12.70 => 12700000
				PutInLatLng:   [2]float64{47580000, 12700000},
				TakeOutLatLng: [2]float64{47590000, 12705000},
				Calibration: &struct {
					StationID string  `json:"stationId"`
					Unit      string  `json:"unit"`
					LW        float64 `json:"lw"`
					MW        float64 `json:"mw"`
					HW        float64 `json:"hw"`
				}{
					StationID: "station-1",
					Unit:      "cm",
					LW:        30,
					MW:        60,
					HW:        120,
				},
			},
			{
				ID:    "test-sec-2",
				River: map[string]string{"de": "Saalach", "en": "Saalach"},
				SectionName: map[string]struct {
					From          string `json:"from"`
					To            string `json:"to"`
					FormattedName string `json:"formattedName"`
				}{
					"de": {From: "Scheffsnoth", To: "Au"},
				},
				Grade:         "II-III",
				PutInLatLng:   [2]float64{47590000, 12705000},
				TakeOutLatLng: [2]float64{47600000, 12710000},
				Calibration: &struct {
					StationID string  `json:"stationId"`
					Unit      string  `json:"unit"`
					LW        float64 `json:"lw"`
					MW        float64 `json:"mw"`
					HW        float64 `json:"hw"`
				}{
					StationID: "station-1",
					Unit:      "cm",
					LW:        30,
					MW:        60,
					HW:        120,
				},
			},
		},
	}

	sectionsBody, _ := json.Marshal(sectionsResp)

	mux.HandleFunc("/v2/sections", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(sectionsBody) //nolint:errcheck
	})

	// Readings endpoint: return gauge readings near the activity's start time.
	mux.HandleFunc("/v2/stations/station-1/readings", func(w http.ResponseWriter, r *http.Request) {
		// Return a reading at a fixed timestamp.
		type readingJSON struct {
			Ts int64   `json:"ts"`
			V  float64 `json:"v"`
		}
		type readingsResp struct {
			Readings map[string][]readingJSON `json:"readings"`
		}
		// Use unix timestamp 0 + offset; the actual value doesn't matter much
		// as long as it's within the query window.
		resp := readingsResp{
			Readings: map[string][]readingJSON{
				"cm":  {{Ts: time.Now().Unix(), V: 47}},
				"m3s": {{Ts: time.Now().Unix(), V: 12.3}},
			},
		}
		body, _ := json.Marshal(resp)
		w.Header().Set("Content-Type", "application/json")
		w.Write(body) //nolint:errcheck
	})

	rivermapSrv := httptest.NewServer(mux)
	t.Cleanup(rivermapSrv.Close)

	// Create the Rivermap client and load its cache.
	rmClient := rivermap.NewClient("test-key", rivermapSrv.URL, "", slog.Default())
	if err := rmClient.RefreshCache(context.Background()); err != nil {
		t.Fatalf("RefreshCache: %v", err)
	}

	// Set up database and user.
	db := openTestDB(t)
	user := setupUser(t, db)
	if err := db.UpdateAutoCreateTrips(user.ID, true); err != nil {
		t.Fatalf("UpdateAutoCreateTrips: %v", err)
	}

	// Create activities with coordinates matching the Rivermap sections.
	// Start near test-sec-1's put-in, end near test-sec-2's take-out.
	acts := []garmin.Activity{
		{
			ProviderID:   "act-rm-1",
			Name:         "River Run",
			Type:         "kayaking",
			Date:         time.Now().Add(-time.Hour),
			StartTime:    time.Now().Add(-time.Hour),
			DurationSecs: 3600,
			DistanceM:    5000,
			StartLat:     47.58,
			StartLng:     12.70,
			EndLat:       47.60,
			EndLng:       12.71,
		},
	}

	mockEFB := &mockEFBProvider{
		findTrackResult: "track-enriched",
	}
	gp := &mockGarminProvider{activities: acts}
	engine := newEngineWithProvider(db, gp, mockEFB)
	engine.rivermap = rmClient

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("SyncUser: %v", err)
	}

	run, err := db.GetSyncRun(runID)
	if err != nil {
		t.Fatalf("GetSyncRun: %v", err)
	}
	if run.ActivitiesSynced != 1 {
		t.Errorf("synced = %d, want 1", run.ActivitiesSynced)
	}
	if run.TripsCreated != 1 {
		t.Errorf("trips_created = %d, want 1", run.TripsCreated)
	}

	// Verify enrichment was passed with multiple sections.
	if !mockEFB.createTripCalled {
		t.Fatal("expected CreateTripFromTrack to be called")
	}
	if mockEFB.lastEnrichment == nil {
		t.Fatal("expected enrichment to be non-nil")
	}

	en := mockEFB.lastEnrichment
	if len(en.Sections) != 2 {
		t.Fatalf("expected 2 sections in enrichment, got %d", len(en.Sections))
	}

	sec0 := en.Sections[0]
	if sec0.SectionName != "Saalach [Lofer - Scheffsnoth]" {
		t.Errorf("Sections[0].SectionName = %q, want %q", sec0.SectionName, "Saalach [Lofer - Scheffsnoth]")
	}
	if sec0.Grade != "III-IV" {
		t.Errorf("Sections[0].Grade = %q, want %q", sec0.Grade, "III-IV")
	}
	if len(sec0.SpotGrades) != 1 || sec0.SpotGrades[0] != "V" {
		t.Errorf("Sections[0].SpotGrades = %v, want [V]", sec0.SpotGrades)
	}
	if sec0.GaugeName != "station-1" {
		t.Errorf("Sections[0].GaugeName = %q, want %q", sec0.GaugeName, "station-1")
	}
	if sec0.GaugeReading != "47 cm" {
		t.Errorf("Sections[0].GaugeReading = %q, want %q", sec0.GaugeReading, "47 cm")
	}
	if sec0.GaugeFlow != "12.3 m3s" {
		t.Errorf("Sections[0].GaugeFlow = %q, want %q", sec0.GaugeFlow, "12.3 m3s")
	}
	if sec0.WaterLevel != "Low water" {
		t.Errorf("Sections[0].WaterLevel = %q, want %q", sec0.WaterLevel, "Low water")
	}

	sec1 := en.Sections[1]
	if sec1.SectionName != "Saalach [Scheffsnoth - Au]" {
		t.Errorf("Sections[1].SectionName = %q, want %q", sec1.SectionName, "Saalach [Scheffsnoth - Au]")
	}
	if sec1.Grade != "II-III" {
		t.Errorf("Sections[1].Grade = %q, want %q", sec1.Grade, "II-III")
	}
	// Same gauge station, readings should be the same (deduplicated).
	if sec1.GaugeReading != "47 cm" {
		t.Errorf("Sections[1].GaugeReading = %q, want %q", sec1.GaugeReading, "47 cm")
	}
}

func TestSync_RivermapEnrichment_NoSectionMatch(t *testing.T) {
	// Rivermap server returns a section far from the activity coordinates.
	mux := http.NewServeMux()

	sectionsBody, _ := json.Marshal(struct {
		Sections []struct {
			ID            string            `json:"id"`
			River         map[string]string `json:"river"`
			Grade         string            `json:"grade"`
			PutInLatLng   [2]float64        `json:"putInLatLng"`
			TakeOutLatLng [2]float64        `json:"takeOutLatLng"`
		} `json:"sections"`
	}{
		Sections: []struct {
			ID            string            `json:"id"`
			River         map[string]string `json:"river"`
			Grade         string            `json:"grade"`
			PutInLatLng   [2]float64        `json:"putInLatLng"`
			TakeOutLatLng [2]float64        `json:"takeOutLatLng"`
		}{
			{
				ID:            "far-sec",
				River:         map[string]string{"de": "Isar"},
				Grade:         "II",
				PutInLatLng:   [2]float64{48137000, 11576000}, // Munich area
				TakeOutLatLng: [2]float64{48200000, 11600000},
			},
		},
	})

	mux.HandleFunc("/v2/sections", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(sectionsBody) //nolint:errcheck
	})

	rivermapSrv := httptest.NewServer(mux)
	t.Cleanup(rivermapSrv.Close)

	rmClient := rivermap.NewClient("test-key", rivermapSrv.URL, "", slog.Default())
	if err := rmClient.RefreshCache(context.Background()); err != nil {
		t.Fatalf("RefreshCache: %v", err)
	}

	db := openTestDB(t)
	user := setupUser(t, db)
	if err := db.UpdateAutoCreateTrips(user.ID, true); err != nil {
		t.Fatalf("UpdateAutoCreateTrips: %v", err)
	}

	// Activity is in Austria, but section is in Munich -- too far.
	acts := []garmin.Activity{
		{
			ProviderID:   "act-no-match",
			Name:         "Paddle",
			Type:         "kayaking",
			Date:         time.Now().Add(-time.Hour),
			StartTime:    time.Now().Add(-time.Hour),
			DurationSecs: 3600,
			DistanceM:    5000,
			StartLat:     47.58,
			StartLng:     12.70,
			EndLat:       47.60,
			EndLng:       12.71,
		},
	}

	mockEFB := &mockEFBProvider{
		findTrackResult: "track-no-enrich",
	}
	gp := &mockGarminProvider{activities: acts}
	engine := newEngineWithProvider(db, gp, mockEFB)
	engine.rivermap = rmClient

	_, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("SyncUser: %v", err)
	}

	// Trip should be created but WITHOUT enrichment.
	if !mockEFB.createTripCalled {
		t.Fatal("expected CreateTripFromTrack to be called")
	}
	if mockEFB.lastEnrichment != nil {
		t.Errorf("expected nil enrichment for non-matching section, got %+v", mockEFB.lastEnrichment)
	}
}

// newMockEFBServerSilentRejection returns a server whose upload endpoint
// answers 200 OK with neither the success marker nor any recognised
// hint pattern — the production silent-rejection shape.
func newMockEFBServerSilentRejection(t *testing.T, body string) *httptest.Server {
	t.Helper()
	const sessionCookie = "mock-session"

	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.FormValue("username") == "efbuser" && r.FormValue("password") == "efbpass" {
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "1"})
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		http.Redirect(w, r, "/login", http.StatusFound)
	})
	mux.HandleFunc("/interpretation/usersmap", func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookie)
		hasSession := err == nil && cookie.Value == "1"
		if !hasSession {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		switch r.Method {
		case http.MethodPost:
			_ = r.ParseMultipartForm(10 << 20)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(body))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html>usersmap</html>"))
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestSyncUser_PersistsResponseDiagnosticsOnSilentRejection(t *testing.T) {
	body := `<html><title>eFB</title><body>Fahrtenbuch Home Meine Tracks</body></html>`
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerSilentRejection(t, body)

	gp := &mockGarminProvider{activities: makeActivities(1)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	if _, err := engine.SyncUser(context.Background(), user.ID, "manual"); err != nil {
		t.Fatalf("SyncUser: %v", err)
	}

	failed, err := db.GetRecentFailedActivities(50, true)
	if err != nil {
		t.Fatalf("GetRecentFailedActivities: %v", err)
	}
	if len(failed) != 1 {
		t.Fatalf("expected 1 failed activity, got %d", len(failed))
	}
	a := failed[0]
	if a.ResponseStatusCode != 200 {
		t.Errorf("ResponseStatusCode = %d, want 200", a.ResponseStatusCode)
	}
	if a.ResponseSizeBytes != len(body) {
		t.Errorf("ResponseSizeBytes = %d, want %d", a.ResponseSizeBytes, len(body))
	}
	if a.ResponseBodyExcerpt != body {
		t.Errorf("ResponseBodyExcerpt = %q, want full body", a.ResponseBodyExcerpt)
	}
	if !strings.Contains(a.ErrorMessage, "upload did not succeed") {
		t.Errorf("ErrorMessage = %q, want contains 'upload did not succeed'", a.ErrorMessage)
	}
}

func TestSyncUser_DownloadFailureSkipsBodyExcerpt(t *testing.T) {
	// Garmin download failure must NOT populate response_* columns —
	// no upload was attempted, so there is no HTTP response to record.
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServer(t)

	gp := &mockGarminProvider{
		activities:  makeActivities(1),
		downloadErr: map[string]error{"act-1": errors.New("garmin: 404")},
	}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	if _, err := engine.SyncUser(context.Background(), user.ID, "manual"); err != nil {
		t.Fatalf("SyncUser: %v", err)
	}

	failed, _ := db.GetRecentFailedActivities(50, true)
	if len(failed) != 1 {
		t.Fatalf("expected 1 failed activity, got %d", len(failed))
	}
	a := failed[0]
	if a.ResponseStatusCode != 0 || a.ResponseSizeBytes != 0 || a.ResponseBodyExcerpt != "" {
		t.Errorf("expected no response diagnostics on download failure, got code=%d size=%d body=%q",
			a.ResponseStatusCode, a.ResponseSizeBytes, a.ResponseBodyExcerpt)
	}
}

func TestDebugUploadOnce_DryRunDoesNotMutate(t *testing.T) {
	body := `<html><title>eFB</title><body>silent rejection page</body></html>`
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerSilentRejection(t, body)

	gp := &mockGarminProvider{activities: makeActivities(1)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	res, err := engine.DebugUploadOnce(context.Background(), user.ID, "act-1", false, false)
	if err != nil {
		t.Fatalf("DebugUploadOnce: %v", err)
	}
	if res.GPXContentBase64 != "" {
		t.Errorf("includeGPX=false must omit GPXContentBase64, got %d bytes", len(res.GPXContentBase64))
	}
	if res.UserID != user.ID || res.GarminActivityID != "act-1" {
		t.Errorf("result identity wrong: %+v", res)
	}
	if res.Upload.StatusCode != http.StatusOK {
		t.Errorf("StatusCode = %d, want 200", res.Upload.StatusCode)
	}
	if res.Upload.ContainsSuccessMarker {
		t.Error("ContainsSuccessMarker should be false for silent rejection")
	}
	if res.Upload.ResponseBody != body {
		t.Errorf("ResponseBody = %q, want full body", res.Upload.ResponseBody)
	}
	if res.Upload.BodySizeBytes != len(body) {
		t.Errorf("BodySizeBytes = %d, want %d", res.Upload.BodySizeBytes, len(body))
	}

	// Crucially: no synced_activities row should have been written.
	failed, _ := db.GetRecentFailedActivities(50, true)
	if len(failed) != 0 {
		t.Errorf("DebugUploadOnce must not write to synced_activities; got %d rows", len(failed))
	}
	// Same for sync_runs.
	runs, _ := db.GetSyncHistory(user.ID, 10)
	if len(runs) != 0 {
		t.Errorf("DebugUploadOnce must not write to sync_runs; got %d rows", len(runs))
	}
}

func TestDebugUploadOnce_BodyTruncation(t *testing.T) {
	pad := strings.Repeat("x", MaxDebugBodyBytes+1024)
	body := `<html><body>` + pad + `</body></html>`
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerSilentRejection(t, body)

	gp := &mockGarminProvider{activities: makeActivities(1)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	res, err := engine.DebugUploadOnce(context.Background(), user.ID, "act-1", false, false)
	if err != nil {
		t.Fatalf("DebugUploadOnce: %v", err)
	}
	if !res.Upload.Truncated {
		t.Error("expected Truncated=true for oversized body")
	}
	if len(res.Upload.ResponseBody) != MaxDebugBodyBytes {
		t.Errorf("len(ResponseBody) = %d, want %d", len(res.Upload.ResponseBody), MaxDebugBodyBytes)
	}
	if res.Upload.BodySizeBytes != len(body) {
		t.Errorf("BodySizeBytes = %d, want %d (full size)", res.Upload.BodySizeBytes, len(body))
	}
}

// mockTripFormEFB is a stateful EFB stand-in for the trip-form debug path:
// uploads succeed, the tracks page lists garmin_act-1.gpx as track 777, and
// the track click answers with clickBody. Submitting the trip form fails the
// test.
type mockTripFormEFB struct {
	*httptest.Server
	// clicks counts track-click POSTs — the request that touches the
	// user's EFB account.
	clicks atomic.Int32
	// associated makes the tracks page show the track as already having a
	// trip ("edit:" instead of "track_id:").
	associated atomic.Bool
	// draftOnClick makes the click itself flip the track to associated, the
	// way EFB would if it attached a draft trip.
	draftOnClick bool
}

func newMockEFBServerTripForm(t *testing.T, clickBody string) *mockTripFormEFB {
	t.Helper()
	const sessionCookie = "mock-session"
	const row = `<html><body><div style="overflow:auto;border:1px solid darkgrey;">garmin_act-1.gpx` +
		`<input type='image' name='%s' title='Fahrt'></div></body></html>`

	m := &mockTripFormEFB{}
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "1"})
		http.Redirect(w, r, "/", http.StatusFound)
	})
	mux.HandleFunc("/interpretation/usersmap", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		switch {
		case r.Method != http.MethodPost:
			button := "track_id:777"
			if m.associated.Load() {
				button = "edit:4242"
			}
			_, _ = fmt.Fprintf(w, row, button)
		case strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data"):
			_, _ = w.Write([]byte("Datenbank gespeichert"))
		default:
			_ = r.ParseForm()
			if r.PostForm.Get("track_id:777.x") == "" {
				t.Errorf("track click posted %v, want track_id:777", r.PostForm)
			}
			m.clicks.Add(1)
			if m.draftOnClick {
				m.associated.Store(true)
			}
			_, _ = w.Write([]byte(clickBody))
		}
	})
	mux.HandleFunc("/trips/create", func(w http.ResponseWriter, _ *http.Request) {
		t.Error("debug-upload must not submit the trip form")
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	m.Server = httptest.NewServer(mux)
	t.Cleanup(m.Close)
	return m
}

func TestDebugUploadOnce_IncludeTripForm(t *testing.T) {
	const form = `<html><body><form method="POST" action="/trips/create">` +
		`<input type="text" name="begdate" value="29.09.2026">` +
		`<select name="waters_store[]"></select>` +
		`<select name="destination"><option value="7" selected>Ziel</option></select>` +
		`</form></body></html>`
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerTripForm(t, form)

	gp := &mockGarminProvider{activities: makeActivities(1)}
	engine := newEngine(db, gp, efb.NewEFBClient(srv.URL))

	res, err := engine.DebugUploadOnce(context.Background(), user.ID, "act-1", false, true)
	if err != nil {
		t.Fatalf("DebugUploadOnce: %v", err)
	}
	tf := res.TripForm
	if tf == nil {
		t.Fatal("includeTripForm=true after a successful upload must populate TripForm")
	}
	if tf.TrackID != "777" || tf.Note != "" {
		t.Errorf("TrackID = %q, Note = %q; want 777 and no note", tf.TrackID, tf.Note)
	}
	if !tf.HasForm || tf.StatusCode != http.StatusOK {
		t.Errorf("HasForm = %v, StatusCode = %d; want true, 200", tf.HasForm, tf.StatusCode)
	}
	if tf.ResponseBody != form || tf.BodySizeBytes != len(form) || tf.Truncated {
		t.Errorf("ResponseBody should be the full raw form, got %d bytes (truncated=%v)", len(tf.ResponseBody), tf.Truncated)
	}
	if got := tf.FormFields["begdate"]; len(got) != 1 || got[0] != "29.09.2026" {
		t.Errorf("FormFields[begdate] = %v, want [29.09.2026]", got)
	}
	if got := tf.FormFields["destination"]; len(got) != 1 || got[0] != "7" {
		t.Errorf("FormFields[destination] = %v, want [7]", got)
	}
	// The signal this capture is after: a water select with nothing to offer.
	if got, ok := tf.FormFields["waters_store[]"]; ok {
		t.Errorf("FormFields[waters_store[]] = %v, want absent for an empty select", got)
	}
	if tf.StillUnassociated == nil || !*tf.StillUnassociated {
		t.Errorf("StillUnassociated = %v, want true: the click left the track alone", tf.StillUnassociated)
	}
	if got := srv.clicks.Load(); got != 1 {
		t.Errorf("track clicks = %d, want exactly 1", got)
	}

	failed, _ := db.GetRecentFailedActivities(50, true)
	runs, _ := db.GetSyncHistory(user.ID, 10)
	if len(failed) != 0 || len(runs) != 0 {
		t.Errorf("DebugUploadOnce must not write to the DB; got %d activities, %d runs", len(failed), len(runs))
	}
}

// TestDebugUploadOnce_TripFormReportsDraftLeftByClick covers the side effect
// an operator must be able to see: if EFB attaches a draft to the track on
// the click alone, the sync will never create a trip for it.
func TestDebugUploadOnce_TripFormReportsDraftLeftByClick(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerTripForm(t, `<html><body><input name="begdate" value="29.09.2026"></body></html>`)
	srv.draftOnClick = true

	gp := &mockGarminProvider{activities: makeActivities(1)}
	engine := newEngine(db, gp, efb.NewEFBClient(srv.URL))

	res, err := engine.DebugUploadOnce(context.Background(), user.ID, "act-1", false, true)
	if err != nil {
		t.Fatalf("DebugUploadOnce: %v", err)
	}
	tf := res.TripForm
	if tf == nil || !tf.HasForm {
		t.Fatalf("expected the fetched form, got %+v", tf)
	}
	if tf.StillUnassociated == nil || *tf.StillUnassociated {
		t.Errorf("StillUnassociated = %v, want false: the click flipped the track", tf.StillUnassociated)
	}
}

// A track that already has a trip has no "Fahrt neu anlegen" button to
// click; the debug call must say so and leave the account alone.
func TestDebugUploadOnce_TripFormTrackAlreadyAssociated(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerTripForm(t, "unused")
	srv.associated.Store(true)

	gp := &mockGarminProvider{activities: makeActivities(1)}
	engine := newEngine(db, gp, efb.NewEFBClient(srv.URL))

	res, err := engine.DebugUploadOnce(context.Background(), user.ID, "act-1", false, true)
	if err != nil {
		t.Fatalf("DebugUploadOnce: %v", err)
	}
	tf := res.TripForm
	if tf == nil {
		t.Fatal("expected a TripForm carrying a note")
	}
	if tf.TrackID != "" || !strings.Contains(tf.Note, "no unassociated track found") {
		t.Errorf("TrackID = %q, Note = %q; want empty ID and a not-found note", tf.TrackID, tf.Note)
	}
	if tf.StatusCode != 0 || tf.StillUnassociated != nil {
		t.Errorf("no form was fetched, got StatusCode = %d, StillUnassociated = %v", tf.StatusCode, tf.StillUnassociated)
	}
	if got := srv.clicks.Load(); got != 0 {
		t.Errorf("track clicks = %d, want 0", got)
	}
}

func TestDebugUploadOnce_TripFormBodyTruncation(t *testing.T) {
	form := `<html><body><input type="text" name="begdate" value="29.09.2026">` +
		`<input type="hidden" name="track_data" value="` + strings.Repeat("y", MaxDebugFormFieldBytes*4) + `">` +
		strings.Repeat("x", MaxDebugTripFormBytes) + `</body></html>`
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerTripForm(t, form)

	gp := &mockGarminProvider{activities: makeActivities(1)}
	engine := newEngine(db, gp, efb.NewEFBClient(srv.URL))

	res, err := engine.DebugUploadOnce(context.Background(), user.ID, "act-1", false, true)
	if err != nil {
		t.Fatalf("DebugUploadOnce: %v", err)
	}
	tf := res.TripForm
	if tf == nil {
		t.Fatal("expected TripForm")
	}
	if !tf.Truncated || len(tf.ResponseBody) != MaxDebugTripFormBytes {
		t.Errorf("Truncated = %v, len(ResponseBody) = %d; want true, %d", tf.Truncated, len(tf.ResponseBody), MaxDebugTripFormBytes)
	}
	if tf.BodySizeBytes != len(form) {
		t.Errorf("BodySizeBytes = %d, want %d (full size)", tf.BodySizeBytes, len(form))
	}
	if got := tf.FormFields["track_data"]; len(got) != 1 || len(got[0]) != MaxDebugFormFieldBytes {
		t.Errorf("FormFields[track_data] should be capped at %d bytes, got %d value(s)", MaxDebugFormFieldBytes, len(got))
	}
	if got := tf.FormFields["begdate"]; len(got) != 1 || got[0] != "29.09.2026" {
		t.Errorf("FormFields[begdate] = %v, want the short value untouched", got)
	}
}

// The trip form is fetched only on request, and only once the track is on
// EFB — a rejected upload has no track to open a form for.
func TestDebugUploadOnce_TripFormOnlyWhenRequestedAndUploaded(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	gp := &mockGarminProvider{activities: makeActivities(1)}

	rejected := newMockEFBServerSilentRejection(t, `<html><body>rejected</body></html>`)
	res, err := newEngine(db, gp, efb.NewEFBClient(rejected.URL)).
		DebugUploadOnce(context.Background(), user.ID, "act-1", false, true)
	if err != nil {
		t.Fatalf("DebugUploadOnce (rejected upload): %v", err)
	}
	if res.TripForm != nil {
		t.Errorf("TripForm must be omitted when the upload did not succeed, got %+v", res.TripForm)
	}

	ok := newMockEFBServerTripForm(t, "unused")
	res, err = newEngine(db, gp, efb.NewEFBClient(ok.URL)).
		DebugUploadOnce(context.Background(), user.ID, "act-1", false, false)
	if err != nil {
		t.Fatalf("DebugUploadOnce (flag off): %v", err)
	}
	if res.TripForm != nil {
		t.Errorf("TripForm must be omitted when not requested, got %+v", res.TripForm)
	}
	if got := ok.clicks.Load(); got != 0 {
		t.Errorf("track clicks = %d, want 0 when the form was not requested", got)
	}
}

func TestSyncUser_SkipsEmptyTrackGPX(t *testing.T) {
	const stubGPX = `<?xml version="1.0" encoding="UTF-8"?>
<gpx creator="Garmin Connect" version="1.1"
  xmlns="http://www.topografix.com/GPX/1/1">
  <metadata><time>2026-01-21T13:12:16.000Z</time></metadata>
  <trk><name>Kajakfahren</name><type>kayaking_v2</type><trkseg/></trk>
</gpx>`

	db := openTestDB(t)
	user := setupUser(t, db)

	// Mock EFB that fails the test if /interpretation/usersmap POST is hit
	// — the engine must short-circuit before uploading an empty GPX.
	var uploadAttempts atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "mock-session", Value: "1"})
		http.Redirect(w, r, "/", http.StatusFound)
	})
	mux.HandleFunc("/interpretation/usersmap", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			uploadAttempts.Add(1)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Datenbank gespeichert"))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	acts := makeActivities(2)
	gp := &mockGarminProvider{
		activities: acts,
		gpxData: map[string][]byte{
			acts[0].ProviderID: []byte(stubGPX), // empty track → must skip
			// acts[1] falls through to the default non-empty GPX in the mock
		},
	}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("SyncUser: %v", err)
	}
	run, err := db.GetSyncRun(runID)
	if err != nil {
		t.Fatalf("GetSyncRun: %v", err)
	}
	if run.ActivitiesSynced != 1 {
		t.Errorf("synced = %d, want 1 (only the non-empty activity)", run.ActivitiesSynced)
	}
	if run.ActivitiesSkipped != 1 {
		t.Errorf("skipped = %d, want 1 (the empty-track activity)", run.ActivitiesSkipped)
	}
	if run.ActivitiesFailed != 0 {
		t.Errorf("failed = %d, want 0 (no upload was attempted for the empty track)", run.ActivitiesFailed)
	}
	if got := uploadAttempts.Load(); got != 1 {
		t.Errorf("EFB upload attempts = %d, want 1 (the empty-track activity must NOT be uploaded)", got)
	}

	status, err := db.GetActivityStatus(user.ID, acts[0].ProviderID)
	if err != nil {
		t.Fatalf("GetActivityStatus: %v", err)
	}
	if status != "no_track_points" {
		t.Errorf("empty-track activity status = %q, want %q", status, "no_track_points")
	}

	// Second sync must remain idempotent: status stays no_track_points,
	// no further uploads, counted as skipped.
	beforeUploads := uploadAttempts.Load()
	runID2, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err != nil {
		t.Fatalf("second SyncUser: %v", err)
	}
	run2, _ := db.GetSyncRun(runID2)
	if run2.ActivitiesSkipped != 2 {
		t.Errorf("second run skipped = %d, want 2 (empty-track + already-synced)", run2.ActivitiesSkipped)
	}
	if got := uploadAttempts.Load(); got != beforeUploads {
		t.Errorf("second sync attempted %d new uploads, want 0", got-beforeUploads)
	}
}

func TestDebugUploadOnce_IncludeGPX(t *testing.T) {
	const gpxBody = `<?xml version="1.0" encoding="UTF-8"?>` +
		`<gpx version="1.1"><trk><name>kayak</name></trk></gpx>`
	body := `<html><title>eFB</title><body>silent rejection page</body></html>`
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerSilentRejection(t, body)

	gp := &mockGarminProvider{
		activities: makeActivities(1),
		gpxData:    map[string][]byte{"act-1": []byte(gpxBody)},
	}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	res, err := engine.DebugUploadOnce(context.Background(), user.ID, "act-1", true, false)
	if err != nil {
		t.Fatalf("DebugUploadOnce: %v", err)
	}
	if res.GPXSizeBytes != len(gpxBody) {
		t.Errorf("GPXSizeBytes = %d, want %d", res.GPXSizeBytes, len(gpxBody))
	}
	decoded, err := base64.StdEncoding.DecodeString(res.GPXContentBase64)
	if err != nil {
		t.Fatalf("decode GPXContentBase64: %v", err)
	}
	if string(decoded) != gpxBody {
		t.Errorf("decoded GPX mismatch:\n got  %q\n want %q", decoded, gpxBody)
	}
	if res.GPXTruncated {
		t.Error("GPXTruncated must be false for a small GPX")
	}
}

func TestDebugUploadOnce_IncludeGPXTruncation(t *testing.T) {
	gpxBody := []byte(strings.Repeat("x", MaxDebugGPXBytes+128))
	body := `<html><title>eFB</title><body>ok</body></html>`
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerSilentRejection(t, body)

	gp := &mockGarminProvider{
		activities: makeActivities(1),
		gpxData:    map[string][]byte{"act-1": gpxBody},
	}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	res, err := engine.DebugUploadOnce(context.Background(), user.ID, "act-1", true, false)
	if err != nil {
		t.Fatalf("DebugUploadOnce: %v", err)
	}
	if res.GPXSizeBytes != len(gpxBody) {
		t.Errorf("GPXSizeBytes = %d, want %d (full size)", res.GPXSizeBytes, len(gpxBody))
	}
	if !res.GPXTruncated {
		t.Error("GPXTruncated must be true when GPX exceeds the cap")
	}
	decoded, err := base64.StdEncoding.DecodeString(res.GPXContentBase64)
	if err != nil {
		t.Fatalf("decode GPXContentBase64: %v", err)
	}
	if len(decoded) != MaxDebugGPXBytes {
		t.Errorf("decoded GPX size = %d, want %d", len(decoded), MaxDebugGPXBytes)
	}
}

// ──────────────────────────────────────────────
// EFB v2026.1 consent gate
// ──────────────────────────────────────────────

const consentGateBody = `<html><head><title>eFB</title></head><body>
<p>Das Hochladen kann erst durchgeführt werden, wenn Ihr
   der anonymisierten Verwendung Eurer Tracks zugestimmt habt.</p>
<form method="post"><input type="submit" name="commit_tracks" value="ich stimme zu"/></form>
</body></html>`

// newMockEFBServerConsentGate authenticates any user/pass and answers
// every POST/GET on /interpretation/usersmap with the consent-gate page.
func newMockEFBServerConsentGate(t *testing.T) *httptest.Server {
	t.Helper()
	const sessionCookie = "mock-session"
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.FormValue("username") == "efbuser" && r.FormValue("password") == "efbpass" {
			http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "1"})
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		http.Redirect(w, r, "/login", http.StatusFound)
	})
	mux.HandleFunc("/interpretation/usersmap", func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookie)
		if err != nil || cookie.Value != "1" {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		_ = r.ParseMultipartForm(10 << 20)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(consentGateBody))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// fakeMailer records every Send call, and then returns err.
type fakeMailer struct {
	mu    stdsync.Mutex
	calls []fakeMailerCall
	err   error
}

type fakeMailerCall struct {
	To          string
	Lang        i18n.Lang
	Name        string
	Data        map[string]any
	SubjectArgs []any
}

func (f *fakeMailer) Send(to string, lang i18n.Lang, name string, data map[string]any, subjectArgs ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeMailerCall{
		To:          to,
		Lang:        lang,
		Name:        name,
		Data:        data,
		SubjectArgs: subjectArgs,
	})
	return f.err
}

func (f *fakeMailer) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeMailer) Last() fakeMailerCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func TestSyncUser_DetectsConsentRequired_SetsFlagAndEmails(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerConsentGate(t)

	gp := &mockGarminProvider{activities: makeActivities(1)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	emailer := &fakeMailer{}
	engine.mailer = emailer

	if _, err := engine.SyncUser(context.Background(), user.ID, "manual"); err != nil {
		t.Fatalf("SyncUser: %v", err)
	}

	required, notifiedAt, err := db.GetEFBConsentState(user.ID)
	if err != nil {
		t.Fatalf("GetEFBConsentState: %v", err)
	}
	if !required {
		t.Error("expected consent_required=true after consent-gate sync")
	}
	if notifiedAt == nil {
		t.Error("expected consent_notified_at to be set after first email")
	}

	if got := emailer.Calls(); got != 1 {
		t.Errorf("emailer calls = %d, want 1", got)
	}

	// retry_count must NOT be incremented on consent_required: this isn't
	// a transient retriable failure, and we don't want activities marked
	// permanent_failure while the user hasn't seen the banner.
	failed, _ := db.GetFailedActivities(user.ID)
	for _, a := range failed {
		if a.RetryCount != 0 {
			t.Errorf("activity %s retry_count = %d, want 0 (consent_required suppresses increment)",
				a.GarminActivityID, a.RetryCount)
		}
	}
}

func TestSyncUser_ConsentRequired_RateLimitsEmail(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	srv := newMockEFBServerConsentGate(t)
	gp := &mockGarminProvider{activities: makeActivities(1)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)
	emailer := &fakeMailer{}
	engine.mailer = emailer

	// Anchor time and step it deterministically.
	t0 := time.Date(2026, 4, 28, 12, 0, 0, 0, time.UTC)
	engine.nowFunc = func() time.Time { return t0 }

	// First sync at t0 → email sent.
	_, _ = engine.SyncUser(context.Background(), user.ID, "manual")
	if got := emailer.Calls(); got != 1 {
		t.Fatalf("after first sync: emailer calls = %d, want 1", got)
	}

	// Second sync 1 day later → still inside 7-day window, no new email.
	engine.nowFunc = func() time.Time { return t0.Add(24 * time.Hour) }
	// Also need to "un-sync" the failed activity so it gets retried.
	// Simpler: feed a second activity.
	gp.activities = append(gp.activities, makeActivities(2)[1])
	_, _ = engine.SyncUser(context.Background(), user.ID, "manual")
	if got := emailer.Calls(); got != 1 {
		t.Errorf("inside 7-day window: emailer calls = %d, want 1 (no new send)", got)
	}

	// Third sync 8 days after the first → outside window, new email.
	engine.nowFunc = func() time.Time { return t0.Add(8 * 24 * time.Hour) }
	gp.activities = append(gp.activities, makeActivities(3)[2])
	_, _ = engine.SyncUser(context.Background(), user.ID, "manual")
	if got := emailer.Calls(); got != 2 {
		t.Errorf("outside 7-day window: emailer calls = %d, want 2", got)
	}
}

func TestSyncUser_SuccessClearsConsentFlag(t *testing.T) {
	db := openTestDB(t)
	user := setupUser(t, db)
	// Pre-set the consent flag, simulating a prior consent-gated sync.
	if err := db.MarkEFBConsentRequired(user.ID); err != nil {
		t.Fatalf("MarkEFBConsentRequired: %v", err)
	}

	// Now sync against a happy mock — uploads succeed.
	srv := newMockEFBServer(t)
	gp := &mockGarminProvider{activities: makeActivities(1)}
	ec := efb.NewEFBClient(srv.URL)
	engine := newEngine(db, gp, ec)

	if _, err := engine.SyncUser(context.Background(), user.ID, "manual"); err != nil {
		t.Fatalf("SyncUser: %v", err)
	}

	required, _, _ := db.GetEFBConsentState(user.ID)
	if required {
		t.Error("expected successful sync to clear consent_required")
	}
}

// TestSyncUser_ConsentEmail_DispatchedViaMailer checks that the engine
// hands the consent email off to the mailer with the expected template
// name, lang taken from the user's preferred_lang, and the consent URL
// in the data map. Template rendering itself lives in mailer/mailer_test.go.
func TestSyncUser_ConsentEmail_DispatchedViaMailer(t *testing.T) {
	cases := []struct {
		preferredLang string
		want          i18n.Lang
	}{
		{"de", i18n.DE},
		{"en", i18n.EN},
		{"", i18n.EN}, // unset → English
	}

	for _, tc := range cases {
		t.Run(tc.preferredLang, func(t *testing.T) {
			db := openTestDB(t)
			user := setupUser(t, db)
			if tc.preferredLang != "" {
				if err := db.UpdatePreferredLang(user.ID, tc.preferredLang); err != nil {
					t.Fatalf("UpdatePreferredLang: %v", err)
				}
			}

			srv := newMockEFBServerConsentGate(t)
			gp := &mockGarminProvider{activities: makeActivities(1)}
			ec := efb.NewEFBClient(srv.URL)
			engine := newEngine(db, gp, ec)

			fm := &fakeMailer{}
			engine.mailer = fm

			if _, err := engine.SyncUser(context.Background(), user.ID, "manual"); err != nil {
				t.Fatalf("SyncUser: %v", err)
			}

			if got := fm.Calls(); got != 1 {
				t.Fatalf("mailer calls = %d, want 1", got)
			}
			call := fm.Last()
			if call.Name != "efb_consent" {
				t.Errorf("template name = %q, want %q", call.Name, "efb_consent")
			}
			if call.Lang != tc.want {
				t.Errorf("lang = %q, want %q", call.Lang, tc.want)
			}
			if got, _ := call.Data["ConsentURL"].(string); !strings.Contains(got, "kanu-efb.de") {
				t.Errorf("ConsentURL = %q, want EFB tracks page", got)
			}
		})
	}
}

func TestIsServer5xxError(t *testing.T) {
	tests := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{fmt.Errorf("some other error"), false},
		{fmt.Errorf("efb: upload failed with status 500: Internal Server Error"), true},
		{fmt.Errorf("efb: upload failed with status 503: Service Unavailable"), true},
		{fmt.Errorf("efb: upload failed with status 403: Forbidden"), false},
		{fmt.Errorf("efb: upload failed with status 200: OK"), false},
	}

	for _, tt := range tests {
		got := isServer5xxError(tt.err)
		if got != tt.want {
			t.Errorf("isServer5xxError(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
}

func TestClassifyEFBError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"session expired", errors.New("efb: session expired during upload (got login page)"), "session_expired"},
		{"5xx", errors.New("efb: upload failed with status 502: x"), "server_error"},
		{"4xx mentioning status 5", errors.New("efb: upload failed with status 404: status 5 items"), "unknown"},
		// Typed flag wins even when the summary picked a different hint.
		{"consent via typed flag", &efb.UploadRejectedError{Summary: "hint: invalid file", ConsentRequired: true}, "consent_required"},
		{"consent via message", &efb.UploadRejectedError{Summary: "hint: EFB consent required: x"}, "consent_required"},
		{"plain rejection", &efb.UploadRejectedError{Summary: "hint: invalid file"}, "upload_rejected"},
		{"network", errors.New("efb: upload request failed: dial tcp"), "network"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := classifyEFBError(tt.err); got != tt.want {
				t.Errorf("classifyEFBError = %q, want %q", got, tt.want)
			}
		})
	}
}

// If the retry set cannot be loaded, the run must abort rather than carry on
// with an empty set — which would make every pending "failed" activity look
// retries-exhausted and skip it silently. The fault is injected by renaming a
// column only GetFailedActivities reads, so GetActivityStatus keeps working
// and the old log-and-continue behaviour would quietly skip act-1.
func TestSyncUser_GetFailedActivitiesErrorAbortsRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	db, err := database.Open(path, testKey)
	if err != nil {
		t.Fatalf("Open DB: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	user := setupUser(t, db)
	if err := db.RecordActivity(user.ID, "act-1", "Paddling Session 1", "kayaking", "2024-01-01", "failed", "earlier error"); err != nil {
		t.Fatalf("RecordActivity: %v", err)
	}

	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	if _, err := raw.Exec(`ALTER TABLE synced_activities RENAME COLUMN response_body_excerpt TO response_body_excerpt_gone`); err != nil {
		t.Fatalf("break synced_activities: %v", err)
	}
	_ = raw.Close()

	gp := &mockGarminProvider{activities: makeActivities(1)}
	ep := &mockEFBProvider{}
	engine := newEngineWithProvider(db, gp, ep)

	runID, err := engine.SyncUser(context.Background(), user.ID, "manual")
	if err == nil || !strings.Contains(err.Error(), "get failed activities") {
		t.Fatalf("SyncUser err = %v, want get failed activities error", err)
	}

	run, err := db.GetSyncRun(runID)
	if err != nil || run == nil {
		t.Fatalf("GetSyncRun: run=%v err=%v", run, err)
	}
	if run.Status != "failed" {
		t.Errorf("status = %q, want failed", run.Status)
	}
	if ep.loginCount != 0 || ep.uploadCount != 0 {
		t.Errorf("EFB logins = %d, uploads = %d, want 0/0", ep.loginCount, ep.uploadCount)
	}
}

// ──────────────────────────────────────────────
// Rejected Garmin logins
// ──────────────────────────────────────────────

// errGarminRejected has the shape the garmin package returns for a dead saved
// login: always unavailable as well as rejected.
var errGarminRejected = fmt.Errorf("%w (%w)", garmin.ErrGarminUnavailable, garmin.ErrGarminLoginRejected)

// garminNights drives an engine through scheduled runs on a stepped clock.
type garminNights struct {
	t      *testing.T
	db     *database.DB
	gp     *mockGarminProvider
	engine *SyncEngine
	mailer *fakeMailer
	now    time.Time
}

func newGarminNights(t *testing.T) *garminNights {
	t.Helper()
	return newGarminNightsOn(t, openTestDB(t))
}

func newGarminNightsOn(t *testing.T, db *database.DB) *garminNights {
	t.Helper()
	n := &garminNights{
		t:      t,
		db:     db,
		gp:     &mockGarminProvider{},
		mailer: &fakeMailer{},
		now:    time.Date(2026, 4, 28, 3, 0, 0, 0, time.UTC),
	}
	n.engine = newEngineWithProvider(n.db, n.gp, &mockEFBProvider{})
	n.engine.nowFunc = func() time.Time { return n.now }
	WithMailer(n.mailer)(n.engine)
	WithBaseURL("https://example.test")(n.engine)
	return n
}

// syncAll performs one scheduled run in which every Garmin listing returns
// listErr, without advancing the clock.
func (n *garminNights) syncAll(listErr error) {
	n.t.Helper()
	n.gp.listErr = listErr
	users, err := n.db.GetSyncableUsers()
	if err != nil {
		n.t.Fatalf("GetSyncableUsers: %v", err)
	}
	if err := n.engine.SyncUsers(context.Background(), users, 1, nil); err != nil {
		n.t.Fatalf("SyncUsers: %v", err)
	}
}

// night performs one scheduled run and moves on to the next night.
func (n *garminNights) night(listErr error) {
	n.t.Helper()
	n.syncAll(listErr)
	n.now = n.now.Add(24 * time.Hour)
}

func (n *garminNights) wantValid(userID int64, want bool, when string) {
	n.t.Helper()
	got, err := n.db.GetGarminCredentialsValid(userID)
	if err != nil {
		n.t.Fatalf("GetGarminCredentialsValid: %v", err)
	}
	if got != want {
		n.t.Fatalf("%s: garmin valid = %v, want %v", when, got, want)
	}
}

func (n *garminNights) wantEmails(want int, when string) {
	n.t.Helper()
	if got := n.mailer.Calls(); got != want {
		n.t.Fatalf("%s: reconnect emails = %d, want %d", when, got, want)
	}
}

func TestSyncUsers_FlagsGarminAfterThreeRejectedNights(t *testing.T) {
	n := newGarminNights(t)
	user := setupUser(t, n.db)

	n.night(errGarminRejected)
	n.wantValid(user.ID, true, "after night 1")
	n.night(errGarminRejected)
	n.wantValid(user.ID, true, "after night 2")
	n.night(errGarminRejected)
	n.wantValid(user.ID, false, "after night 3")

	users, err := n.db.GetSyncableUsers()
	if err != nil {
		t.Fatalf("GetSyncableUsers: %v", err)
	}
	if len(users) != 0 {
		t.Errorf("syncable users = %d, want 0", len(users))
	}

	diag, err := n.db.GetFeedbackDiagnostics(user.ID)
	if err != nil {
		t.Fatalf("GetFeedbackDiagnostics: %v", err)
	}
	if !diag.GarminInvalid {
		t.Error("GarminInvalid = false, want true")
	}
	// Spelled out rather than taken from the constant: users see this text.
	const wantReason = "Garmin no longer accepts the saved login, please reconnect"
	if diag.GarminLastError != wantReason {
		t.Errorf("GarminLastError = %q, want %q", diag.GarminLastError, wantReason)
	}
}

func TestSyncUsers_SuccessResetsRejectedNights(t *testing.T) {
	n := newGarminNights(t)
	user := setupUser(t, n.db)

	n.night(errGarminRejected)
	n.night(errGarminRejected)
	n.night(nil)
	n.night(errGarminRejected)
	n.night(errGarminRejected)
	n.wantValid(user.ID, true, "two rejected nights after a success")

	n.night(errGarminRejected)
	n.wantValid(user.ID, false, "three rejected nights after a success")
}

// An outage says nothing about the saved login: it neither counts towards the
// limit nor clears what was counted before it.
func TestSyncUsers_PlainUnavailableNeverCounts(t *testing.T) {
	n := newGarminNights(t)
	user := setupUser(t, n.db)

	for range 5 {
		n.night(garmin.ErrGarminUnavailable)
	}
	n.wantValid(user.ID, true, "after five plain outages")

	n.night(errGarminRejected)
	n.night(errGarminRejected)
	n.night(garmin.ErrGarminUnavailable)
	n.wantValid(user.ID, true, "two rejected nights and an outage")
	n.night(errGarminRejected)
	n.wantValid(user.ID, false, "third rejected night after an outage")
}

// The nightly workflow re-kicks a failed run several times within one night.
func TestSyncUsers_SameNightRekickCountsOnce(t *testing.T) {
	n := newGarminNights(t)
	user := setupUser(t, n.db)

	for range 3 {
		n.syncAll(errGarminRejected)
	}
	n.wantValid(user.ID, true, "after three runs in one night")
}

func TestSyncUser_ManualRejectionsNeverCount(t *testing.T) {
	n := newGarminNights(t)
	user := setupUser(t, n.db)

	n.gp.listErr = errGarminRejected
	for range 3 {
		if _, err := n.engine.SyncUser(context.Background(), user.ID, "manual"); !errors.Is(err, garmin.ErrGarminLoginRejected) {
			t.Fatalf("SyncUser err = %v, want ErrGarminLoginRejected", err)
		}
		n.now = n.now.Add(24 * time.Hour)
	}
	n.night(errGarminRejected)
	n.night(errGarminRejected)
	n.wantValid(user.ID, true, "three manual rejections and two rejected nights")
}

// Many users rejected at once points at Garmin, not at their logins.
func TestSyncUsers_WidespreadRejectionFlagsNobody(t *testing.T) {
	n := newGarminNights(t)
	var ids []int64
	for range 6 {
		ids = append(ids, setupUser(t, n.db).ID)
	}

	for range 4 {
		n.night(errGarminRejected)
	}
	for _, id := range ids {
		n.wantValid(id, true, fmt.Sprintf("user %d after four widespread nights", id))
	}
	n.wantEmails(0, "after four widespread nights")
}

func TestGarminRejectionsWidespread(t *testing.T) {
	tests := []struct {
		rejected, attempted int
		want                bool
	}{
		{0, 0, false},
		{4, 4, false},
		{5, 20, true},
		{5, 21, false},
		{25, 100, true},
	}
	for _, tt := range tests {
		if got := garminRejectionsWidespread(tt.rejected, tt.attempted); got != tt.want {
			t.Errorf("garminRejectionsWidespread(%d, %d) = %v, want %v", tt.rejected, tt.attempted, got, tt.want)
		}
	}
}

// A run that is cancelled, by a deadline or a second EFB rate limit, still
// counts the rejections it saw and sends the emails that result from them.
func TestSyncUsers_CountsRejectionsOfCancelledRun(t *testing.T) {
	n := newGarminNights(t)
	user := setupUser(t, n.db)
	n.night(errGarminRejected)
	n.night(errGarminRejected)

	users, err := n.db.GetSyncableUsers()
	if err != nil {
		t.Fatalf("GetSyncableUsers: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err = n.engine.SyncUsers(ctx, users, 1, func(UserSyncResult) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("SyncUsers err = %v, want context.Canceled", err)
	}

	n.wantValid(user.ID, false, "third rejected night in a cancelled run")
	n.wantEmails(1, "third rejected night in a cancelled run")
}

func TestSyncUsers_EmailsOnceWhenGarminFlagged(t *testing.T) {
	n := newGarminNights(t)
	user := setupUser(t, n.db)
	if err := n.db.UpdatePreferredLang(user.ID, "de"); err != nil {
		t.Fatalf("UpdatePreferredLang: %v", err)
	}

	n.night(errGarminRejected)
	n.wantEmails(0, "after night 1")
	n.night(errGarminRejected)
	n.wantEmails(0, "after night 2")
	n.night(errGarminRejected)
	n.wantEmails(1, "after night 3")
	n.night(errGarminRejected)
	n.night(errGarminRejected)
	n.wantEmails(1, "after night 5")

	call := n.mailer.Last()
	if call.Name != "garmin_reconnect" {
		t.Errorf("template = %q, want garmin_reconnect", call.Name)
	}
	if call.To != user.Email {
		t.Errorf("to = %q, want %q", call.To, user.Email)
	}
	if call.Lang != i18n.DE {
		t.Errorf("lang = %q, want %q", call.Lang, i18n.DE)
	}
	if got, want := call.Data["SettingsURL"], "https://example.test/settings/garmin"; got != want {
		t.Errorf("SettingsURL = %v, want %q", got, want)
	}
}

// These errors break the connection at once, without counting nights.
func TestSyncUsers_EmailsOnDefinitiveGarminFailure(t *testing.T) {
	for name, listErr := range map[string]error{
		"auth":         garmin.ErrGarminAuth,
		"mfa required": garmin.ErrGarminMFARequired,
	} {
		t.Run(name, func(t *testing.T) {
			n := newGarminNights(t)
			setupUser(t, n.db)
			// BASE_URL may be configured with a trailing slash.
			WithBaseURL("https://example.test/")(n.engine)

			n.night(listErr)
			n.wantEmails(1, "after the failing night")
			if got, want := n.mailer.Last().Data["SettingsURL"], "https://example.test/settings/garmin"; got != want {
				t.Errorf("SettingsURL = %v, want %q", got, want)
			}
			n.night(listErr)
			n.wantEmails(1, "a night later")
		})
	}
}

// Cancelling a run kills the Python process mid-login, and what it leaves on
// stderr can read as an authentication failure.
func TestSyncUsers_CancelledLoginDoesNotDisconnect(t *testing.T) {
	n := newGarminNights(t)
	user := setupUser(t, n.db)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n.gp.onList = cancel
	n.gp.listErr = garmin.ErrGarminAuth

	err := n.engine.SyncUsers(ctx, []database.User{*user}, 1, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("SyncUsers err = %v, want context.Canceled", err)
	}

	n.wantValid(user.ID, true, "after the cancelled run")
	n.wantEmails(0, "after the cancelled run")
	due, err := n.db.UsersDueGarminReconnectEmail()
	if err != nil {
		t.Fatalf("UsersDueGarminReconnectEmail: %v", err)
	}
	if len(due) != 0 {
		t.Errorf("due users = %v, want none", due)
	}
}

// BASE_URL is optional at startup, so a missing one must not disable the emails
// unnoticed.
func TestSyncUsers_WarnsWhenReconnectEmailsLackBaseURL(t *testing.T) {
	n := newGarminNights(t)
	user := setupUser(t, n.db)
	var logs bytes.Buffer
	n.engine.logger = slog.New(slog.NewTextHandler(&logs, nil))
	WithBaseURL("")(n.engine)
	const warning = "garmin reconnect emails not sent: no base URL configured"

	n.night(nil)
	if strings.Contains(logs.String(), warning) {
		t.Errorf("warned with nobody due:\n%s", logs.String())
	}

	n.night(garmin.ErrGarminAuth)
	n.wantEmails(0, "without a base URL")
	if got := strings.Count(logs.String(), warning); got != 1 {
		t.Errorf("warnings = %d, want 1:\n%s", got, logs.String())
	}
	if !strings.Contains(logs.String(), "waiting=1") {
		t.Errorf("warning lacks the number of users waiting:\n%s", logs.String())
	}
	due, err := n.db.UsersDueGarminReconnectEmail()
	if err != nil {
		t.Fatalf("UsersDueGarminReconnectEmail: %v", err)
	}
	if len(due) != 1 || due[0].ID != user.ID {
		t.Errorf("due users = %v, want only user %d", due, user.ID)
	}
}

// The server can restart in the middle of a run. The next run no longer syncs a
// user whose connection is already invalid, so the email has to be noted before
// the run moves on.
func TestSyncUsers_MarksReconnectEmailDueDuringRun(t *testing.T) {
	n := newGarminNights(t)
	user := setupUser(t, n.db)
	n.gp.listErr = garmin.ErrGarminAuth

	var due []database.User
	var dueErr error
	err := n.engine.SyncUsers(context.Background(), []database.User{*user}, 1, func(UserSyncResult) {
		due, dueErr = n.db.UsersDueGarminReconnectEmail()
	})
	if err != nil {
		t.Fatalf("SyncUsers: %v", err)
	}
	if dueErr != nil {
		t.Fatalf("UsersDueGarminReconnectEmail: %v", dueErr)
	}
	if len(due) != 1 || due[0].ID != user.ID {
		t.Errorf("due users when the user's sync finished = %v, want only user %d", due, user.ID)
	}
}

// Nothing syncs an invalid connection again, so an email that is not noted in
// the same write as the invalidation is lost if the server stops in between.
// The trigger refuses any write that leaves that gap.
func TestSyncUsers_InvalidatesAndNotesEmailInOneWrite(t *testing.T) {
	for name, tc := range map[string]struct {
		listErr error
		nights  int
	}{
		"refused login":        {garmin.ErrGarminAuth, 1},
		"MFA required":         {garmin.ErrGarminMFARequired, 1},
		"third rejected night": {errGarminRejected, 3},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "x.db")
			db, err := database.Open(path, testKey)
			if err != nil {
				t.Fatalf("Open DB: %v", err)
			}
			t.Cleanup(func() { db.Close() })
			raw, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatalf("sql.Open: %v", err)
			}
			_, err = raw.Exec(`
				CREATE TRIGGER no_silent_invalidation
				BEFORE UPDATE ON garmin_credentials
				WHEN OLD.is_valid = 1 AND NEW.is_valid = 0 AND NEW.reconnect_email_due = 0
				BEGIN SELECT RAISE(ABORT, 'invalidated without an email due'); END`)
			raw.Close()
			if err != nil {
				t.Fatalf("create trigger: %v", err)
			}

			n := newGarminNightsOn(t, db)
			user := setupUser(t, db)
			for range tc.nights {
				n.night(tc.listErr)
			}
			n.wantValid(user.ID, false, "after the last night")
			n.wantEmails(1, "after the last night")
		})
	}
}

// By the time of the retry the user is no longer syncable, so the run that
// repeats the email has no users to sync.
func TestSyncUsers_RetriesReconnectEmailAfterSendFailure(t *testing.T) {
	n := newGarminNights(t)
	setupUser(t, n.db)

	n.mailer.err = errors.New("mail service down")
	n.night(garmin.ErrGarminAuth)
	n.wantEmails(1, "failed attempt")

	n.mailer.err = nil
	users, err := n.db.GetSyncableUsers()
	if err != nil || len(users) != 0 {
		t.Fatalf("syncable users = %d, err = %v, want none", len(users), err)
	}
	n.night(nil)
	n.wantEmails(2, "retry on the next night")
	n.night(nil)
	n.wantEmails(2, "a night after the successful retry")
}

func TestSyncUsers_NoReconnectEmailWhenReconnectedFirst(t *testing.T) {
	n := newGarminNights(t)
	user := setupUser(t, n.db)

	n.mailer.err = errors.New("mail service down")
	n.night(garmin.ErrGarminAuth)
	n.wantEmails(1, "failed attempt")

	n.mailer.err = nil
	if err := n.db.SaveGarminCredentials(user.ID, "garmin@example.com", "newpass"); err != nil {
		t.Fatalf("SaveGarminCredentials: %v", err)
	}
	n.night(nil)
	n.wantEmails(1, "after reconnecting")
}

// Someone who starts a sync sees the error on the page. The nightly run must
// not email them about it later either.
func TestSyncUser_ManualGarminFailureSendsNoEmail(t *testing.T) {
	n := newGarminNights(t)
	user := setupUser(t, n.db)

	n.gp.listErr = garmin.ErrGarminAuth
	if _, err := n.engine.SyncUser(context.Background(), user.ID, "manual"); !errors.Is(err, garmin.ErrGarminAuth) {
		t.Fatalf("SyncUser err = %v, want ErrGarminAuth", err)
	}
	n.wantValid(user.ID, false, "after the manual sync")
	n.wantEmails(0, "after the manual sync")
	n.night(nil)
	n.wantEmails(0, "after the next nightly run")
}
