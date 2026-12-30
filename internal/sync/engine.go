// Package sync implements the per-user sync orchestration: fetch activities
// from Garmin, upload GPX files to EFB, and track results in the database.
package sync

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"time"

	"efb-connector/internal/database"
	"efb-connector/internal/efb"
	"efb-connector/internal/garmin"
	"efb-connector/internal/i18n"
	"efb-connector/internal/metrics"
	"efb-connector/internal/rivermap"
)

// Mailer is the minimal templated-email dependency used by the engine
// for user-facing notifications (e.g. the EFB consent-required email and the
// Garmin reconnect email).
// Implemented by *mailer.Mailer in production and a fake in tests; kept
// narrow here so the sync package doesn't import internal/mailer.
type Mailer interface {
	Send(to string, lang i18n.Lang, name string, data map[string]any, subjectArgs ...any) error
}

// ConsentEmailRateLimit caps how often a single user is emailed about
// the EFB v2026.1 track-usage consent gate while it remains unresolved.
const ConsentEmailRateLimit = 7 * 24 * time.Hour

// efbConsentURL is the EFB tracks page where the user accepts the
// v2026.1 track-usage agreement. Linked from the consent-required
// email and surfaced as the action target there.
const efbConsentURL = "https://efb.kanu-efb.de/interpretation/usersmap"

// garminRejectedNightsLimit is how many nights Garmin has to reject a user's
// saved login before we ask them to reconnect. A single rejection can also be
// Garmin having a bad night.
const garminRejectedNightsLimit = 3

// garminRejectedMinGap is the minimum time between two counted rejections. The
// nightly workflow may start the run several times in one night, and those
// runs must count once.
const garminRejectedMinGap = 12 * time.Hour

// garminWidespreadMinUsers and garminWidespreadPercent describe a run in which
// so many logins were rejected that the cause is more likely Garmin than the
// users. Both have to be reached: the minimum keeps a handful of dead logins in
// a small run from looking like an outage.
const (
	garminWidespreadMinUsers = 5
	garminWidespreadPercent  = 25
)

// garminReconnectReason is stored as the user's last Garmin error. It does not
// blame the password, because the cause is only inferred.
const garminReconnectReason = "Garmin no longer accepts the saved login, please reconnect"

// SyncEngine orchestrates the per-user sync flow.
type SyncEngine struct {
	db     *database.DB
	garmin garmin.GarminProvider
	logger *slog.Logger

	// newEFBSession creates a fresh EFBProvider for each user sync. Each
	// instance gets its own cookie jar / session, which prevents concurrent
	// workers from overwriting each other's EFB sessions.
	newEFBSession func() efb.EFBProvider

	// tokenStoreBase is the base directory for per-user Garmin token stores.
	tokenStoreBase string

	// rivermap is the optional Rivermap client for trip enrichment. nil if not configured.
	rivermap *rivermap.Client

	// mailer sends the consent-required and Garmin reconnect emails. nil
	// disables the email path (engine still flips the DB flags).
	mailer Mailer

	// baseURL is the public URL of this service without a trailing slash,
	// used for links in emails. Empty disables emails that need such a link.
	baseURL string

	// nowFunc returns the current time. Overridable in tests so the
	// 7-day email rate limit can be exercised without sleeping.
	nowFunc func() time.Time

	// sleepFunc is called between uploads; overridden in tests to avoid delays.
	sleepFunc func(min, max time.Duration)

	// interUserPacing is the base gap between users in SyncUsers, sized
	// to stay comfortably under EFB's per-IP login rate-limit threshold.
	// A 0–20% random jitter is added on top by pacingDelay so we don't
	// hit EFB on a perfectly regular clock.
	interUserPacing time.Duration

	// rateLimitBackoff is how long SyncUsers sleeps after the first
	// *efb.LoginRateLimitedError before attempting the next user. A
	// second rate-limit after the backoff cancels the run. Tests set
	// this to 0 via WithRateLimitBackoff (or WithoutSleep) to keep
	// fast.
	rateLimitBackoff time.Duration
}

// Option configures a [SyncEngine] at construction time.
type Option func(*SyncEngine)

// WithRivermap enables Rivermap enrichment for trip entries.
func WithRivermap(c *rivermap.Client) Option {
	return func(s *SyncEngine) { s.rivermap = c }
}

// WithMailer wires the templated email dispatcher used for user-facing
// notifications (the EFB consent-required and Garmin reconnect emails).
// When unset the engine still flips the DB flags but no email is
// dispatched.
func WithMailer(m Mailer) Option {
	return func(s *SyncEngine) { s.mailer = m }
}

// WithBaseURL sets the public URL of this service, which emails link to. When
// unset no Garmin reconnect email is sent.
func WithBaseURL(u string) Option {
	return func(s *SyncEngine) { s.baseURL = strings.TrimRight(u, "/") }
}

// WithoutSleep removes inter-upload delays. Intended for tests and dev mode.
func WithoutSleep() Option {
	return func(s *SyncEngine) {
		s.sleepFunc = func(_, _ time.Duration) {}
		s.interUserPacing = 0
		s.rateLimitBackoff = 0
	}
}

// WithInterUserPacing overrides the gap between users in SyncUsers. The
// default keeps the bulk runner under EFB's per-IP login rate limit;
// tests pass 0 to skip the wait.
func WithInterUserPacing(d time.Duration) Option {
	return func(s *SyncEngine) { s.interUserPacing = d }
}

// WithRateLimitBackoff overrides how long SyncUsers sleeps after the
// first EFB login rate-limit hit before attempting the next user. Tests
// pass 0 so the recovery path runs synchronously.
func WithRateLimitBackoff(d time.Duration) Option {
	return func(s *SyncEngine) { s.rateLimitBackoff = d }
}

// NewSyncEngine creates a SyncEngine with the given dependencies.
// newEFBSession is called once per user sync to obtain a fresh EFBProvider
// with its own session state, avoiding cookie-jar collisions between
// concurrent workers.
//
// Optional behavior (Rivermap enrichment, email notifications, sleep
// disabling) is configured via [Option] values.
func NewSyncEngine(db *database.DB, gp garmin.GarminProvider, newEFBSession func() efb.EFBProvider, logger *slog.Logger, opts ...Option) *SyncEngine {
	var tokenBase string
	if info, err := os.Stat("/data"); err == nil && info.IsDir() {
		tokenBase = "/data/garmin_tokens"
	} else {
		home, _ := os.UserHomeDir()
		tokenBase = filepath.Join(home, ".config", "efb-connector", "garmin_tokens")
	}
	s := &SyncEngine{
		db:             db,
		garmin:         gp,
		newEFBSession:  newEFBSession,
		logger:         logger,
		tokenStoreBase: tokenBase,
		nowFunc:        time.Now,
		sleepFunc: func(min, max time.Duration) {
			jitter := min + time.Duration(rand.Int64N(int64(max-min)))
			time.Sleep(jitter)
		},
		interUserPacing:  30 * time.Second,
		rateLimitBackoff: 30 * time.Minute,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// ErrInvalidDateRange is returned when the caller provides an invalid custom
// date range (e.g. start after end, range too large).
var ErrInvalidDateRange = errors.New("sync: invalid date range")

// MaxCustomRangeDays is the maximum span allowed for a custom date range sync.
const MaxCustomRangeDays = 365

// SyncOptions configures a single sync run. Zero-valued fields fall back to
// the user's default SyncDays setting.
type SyncOptions struct {
	Start time.Time
	End   time.Time
}

// activityToSync holds either a new activity from Garmin or a previously failed
// activity being retried.
type activityToSync struct {
	garminID     string
	name         string
	actType      string
	date         string
	startTime    time.Time
	durationSecs float64
	startLat     float64
	startLng     float64
	endLat       float64
	endLng       float64
	isRetry      bool
}

// tripMeta is what gets recorded with the activity so that a retry rebuilt
// from synced_activities (once the activity has left the Garmin window) can
// still create its trip.
func (a activityToSync) tripMeta() database.ActivityTripMeta {
	return database.ActivityTripMeta{
		StartTime:    a.startTime,
		DurationSecs: a.durationSecs,
		StartLat:     a.startLat,
		StartLng:     a.startLng,
		EndLat:       a.endLat,
		EndLng:       a.endLng,
	}
}

// SyncUser runs a full sync for one user using the default time window.
// Returns the sync_run ID.
func (s *SyncEngine) SyncUser(ctx context.Context, userID int64, trigger string) (int64, error) {
	return s.SyncUserWithOptions(ctx, userID, trigger, SyncOptions{})
}

// SyncUserWithOptions runs a sync for one user. If opts specifies a custom
// date range it is validated and used; otherwise the user's SyncDays default
// is applied. Returns the sync_run ID.
func (s *SyncEngine) SyncUserWithOptions(ctx context.Context, userID int64, trigger string, opts SyncOptions) (int64, error) {
	runID, _, err := s.syncUserReportingLogin(ctx, userID, trigger, opts)
	return runID, err
}

// syncUserReportingLogin is the implementation behind SyncUserWithOptions. It
// additionally reports whether the EFB login endpoint was hit, which the bulk
// runner (SyncUsers) needs to decide whether inter-user pacing applies. Public
// callers go through SyncUserWithOptions and don't see this signal.
func (s *SyncEngine) syncUserReportingLogin(ctx context.Context, userID int64, trigger string, opts SyncOptions) (int64, bool, error) {
	log := s.logger.With("user_id", userID, "trigger", trigger)

	// Load the user once, used for both time window resolution and feature flags.
	user, err := s.db.GetUserByID(userID)
	if err != nil {
		return 0, false, fmt.Errorf("sync: get user: %w", err)
	}
	if user == nil {
		return 0, false, fmt.Errorf("sync: user %d not found", userID)
	}

	// Resolve time window.
	start, end, err := s.resolveTimeWindowFromUser(user, opts)
	if err != nil {
		return 0, false, err
	}
	log.Info("sync time window", "start", start.Format("2006-01-02"), "end", end.Format("2006-01-02"))

	// 1. Create sync_run record.
	runID, err := s.db.CreateSyncRun(userID, trigger)
	if err != nil {
		return 0, false, fmt.Errorf("sync: create sync run: %w", err)
	}
	log = log.With("run_id", runID)
	log.Info("sync run started")
	syncStart := time.Now()

	// Run the sync and capture results.
	found, synced, skipped, failed, tripsCreated, loggedIn, syncErr := s.doSync(ctx, userID, runID, log, start, end, syncPrefsFor(user))

	// 8. Determine final status.
	status := "completed"
	errMsg := ""
	if syncErr != nil {
		errMsg = syncErr.Error()
		if synced > 0 {
			status = "partial"
		} else {
			status = "failed"
		}
	} else if failed > 0 && synced > 0 {
		status = "partial"
	} else if failed > 0 && synced == 0 {
		status = "failed"
	}

	// Update sync_run with final counts and status.
	if updateErr := s.db.UpdateSyncRun(runID, status, found, synced, skipped, failed, tripsCreated, errMsg); updateErr != nil {
		log.Error("failed to update sync run", "error", updateErr)
	}

	log.Info("sync run finished",
		"status", status,
		"found", found,
		"synced", synced,
		"skipped", skipped,
		"failed", failed,
		"trips_created", tripsCreated,
	)

	metrics.ObserveSyncRun(trigger, status, time.Since(syncStart).Seconds(), found, synced, skipped, failed, tripsCreated)

	return runID, loggedIn, syncErr
}

// resolveTimeWindowFromUser returns the start/end for a sync run given an
// already-loaded user. Custom ranges are validated; zero-valued opts fall back
// to the user's SyncDays default.
func (s *SyncEngine) resolveTimeWindowFromUser(user *database.User, opts SyncOptions) (time.Time, time.Time, error) {
	if !opts.Start.IsZero() && !opts.End.IsZero() {
		if !opts.Start.Before(opts.End) {
			return time.Time{}, time.Time{}, fmt.Errorf("%w: start must be before end", ErrInvalidDateRange)
		}
		now := time.Now()
		end := opts.End
		if end.After(now) {
			end = now
		}
		if end.Sub(opts.Start).Hours()/24 > float64(MaxCustomRangeDays) {
			return time.Time{}, time.Time{}, fmt.Errorf("%w: range exceeds %d days", ErrInvalidDateRange, MaxCustomRangeDays)
		}
		return opts.Start, end, nil
	}

	end := time.Now()
	start := end.AddDate(0, 0, -user.SyncDays)
	return start, end, nil
}

// syncPrefs is the per-user configuration doSync needs, lifted off the
// users row so the signature does not grow a positional argument per
// setting.
type syncPrefs struct {
	AutoCreateTrips bool
	EnrichTrips     bool
	// MatchByName and NameKeywords drive the name fallback in the
	// provider; NameKeywords additionally exempts the activities it admits
	// from SelectedCategories (see the selection loop below).
	MatchByName        bool
	NameKeywords       []string
	SelectedCategories []string
}

func syncPrefsFor(user *database.User) syncPrefs {
	p := syncPrefs{
		AutoCreateTrips:    user.AutoCreateTrips,
		EnrichTrips:        user.EnrichTrips,
		MatchByName:        user.MatchByName,
		SelectedCategories: user.SelectedActivityTypes,
	}
	if user.MatchByName {
		// Keywords are an extension of the toggle, not a feature of their
		// own: with it off they must neither reach the script nor bypass
		// the selection.
		p.NameKeywords = user.NameKeywords
	}
	return p
}

// doSync performs the actual sync work and returns counters.
// The loggedIn return reports whether the EFB login endpoint was hit (login
// attempted, regardless of outcome). The bulk runner uses it to decide whether
// the inter-user pacing is needed: it throttles EFB logins, so a user that did
// no upload work — and thus never logged in — must not be paced. This is a
// distinct signal rather than something inferred from the counters, because the
// post-login no-track-points skip makes found==skipped possible even when a
// login did happen.
func (s *SyncEngine) doSync(ctx context.Context, userID, runID int64, log *slog.Logger, start, end time.Time, prefs syncPrefs) (found, synced, skipped, failed, tripsCreated int, loggedIn bool, err error) {
	// 2. Get Garmin credentials.
	garminEmail, garminPass, err := s.db.GetGarminCredentials(userID)
	if err != nil {
		return 0, 0, 0, 0, 0, false, fmt.Errorf("sync: get garmin credentials: %w", err)
	}
	tokenDir := filepath.Join(s.tokenStoreBase, fmt.Sprintf("%d", userID))
	if err := os.MkdirAll(tokenDir, 0700); err != nil {
		log.Error("failed to create garmin token store", "error", err)
	}
	garminCreds := garmin.GarminCredentials{
		Email:          garminEmail,
		Password:       garminPass,
		TokenStorePath: tokenDir,
	}

	// 3. List activities from Garmin.
	activities, diag, err := s.garmin.ListActivities(ctx, garminCreds, start, end, garmin.ListOptions{
		MatchByName:  prefs.MatchByName,
		NameKeywords: prefs.NameKeywords,
	})
	if err != nil {
		// On auth failure: mark credentials invalid.
		if errors.Is(err, garmin.ErrGarminAuth) || errors.Is(err, garmin.ErrGarminMFARequired) {
			// A cancelled run kills the Python process mid-login, and what
			// it leaves on stderr can read as an authentication failure.
			if ctx.Err() != nil {
				log.Warn("garmin auth failure in a cancelled run, keeping credentials", "error", err)
			} else {
				log.Warn("garmin auth failure, invalidating credentials", "error", err)
				if invErr := s.db.InvalidateGarminCredentials(userID, err.Error()); invErr != nil {
					log.Error("failed to invalidate garmin credentials", "error", invErr)
				}
			}
		}
		return 0, 0, 0, 0, 0, false, fmt.Errorf("sync: list activities: %w", err)
	}

	// Apply the per-user activity-type selection (users.selected_activity_types).
	// Python's filter admits everything under Garmin's Water Sports parent —
	// sailing and motorboating as much as kayaking — so this is where a user's
	// choice about what belongs in their logbook is enforced, before any GPX is
	// downloaded.
	//
	// Only activities that map to a *known* category are subject to the choice.
	// One that maps to nothing (unrecognised typeKey outside the water-sports
	// parent) is kept regardless — see garmin.CategoryForActivity for why that
	// conservative default survives, and why it no longer lets whole sports
	// through unasked.
	//
	// The one deliberate exception: an activity the user's own keywords
	// (users.name_keywords) admitted. The built-in name patterns would file
	// "Drachenbootrudern" under Rowing and drop it for a user who unticked
	// Rowing — but they typed "Drachenboot" precisely to get it, so a keyword
	// match is kept without consulting the selection. Same parent-17 guard as
	// the script, so this can only ever exempt what the fallback let in.
	excludedCount := 0
	keywordMatched := 0
	selectedSet := make(map[string]struct{}, len(prefs.SelectedCategories))
	for _, c := range prefs.SelectedCategories {
		selectedSet[c] = struct{}{}
	}
	kept := activities[:0]
	for _, act := range activities {
		if prefs.MatchByName && act.ParentTypeID == garmin.GenericFitnessParentTypeID &&
			garmin.NameMatchesKeywords(act.Name, prefs.NameKeywords) {
			keywordMatched++
			kept = append(kept, act)
			continue
		}
		cat, known := garmin.CategoryForActivity(act.Type, act.ParentTypeID, act.Name)
		if known {
			if _, want := selectedSet[cat]; !want {
				excludedCount++
				continue
			}
		}
		kept = append(kept, act)
	}
	activities = kept

	log.Info("fetched garmin activities",
		"count", len(activities),
		"raw_count", diag.RawCount,
		"type_keys_seen", diag.TypeKeysSeen,
		"name_matched_count", diag.NameMatchedCount,
		"keyword_matched_count", keywordMatched,
		"excluded_count", excludedCount,
	)

	// Persist pre-filter diagnostics on the sync_run so the dashboard can
	// later render a "we saw cycling/running but no kayaking" hint, and
	// expose how many name-fallback recoveries happened this run, without
	// re-running Garmin. Best-effort: a failure here doesn't abort the sync.
	if recErr := s.db.RecordSyncDiagnostics(runID, diag.RawCount, diag.TypeKeysSeen, diag.NameMatchedCount, excludedCount); recErr != nil {
		log.Warn("failed to record sync diagnostics", "error", recErr)
	}

	// Self-heal: Garmin auth currently works (cached refresh token or stored
	// password). No-op when is_valid is already 1; rescues users stuck after
	// a transient failure flipped the flag and nothing reset it.
	if revErr := s.db.RevalidateGarminCredentials(userID); revErr != nil {
		log.Warn("failed to revalidate garmin credentials", "error", revErr)
	}

	// 5 & 6. Build list of activities to sync (new + retriable).
	//
	// Build a set of failed activity IDs eligible for retry so we can mark
	// activities coming from the Garmin list as retries when they were
	// previously recorded as failed.
	// Abort on error rather than carry on with an empty set: the status
	// switch below treats a "failed" activity missing from failedSet as
	// retries-exhausted, so every pending retry would be skipped silently.
	// A persistent error therefore blocks this user's syncs until fixed —
	// preferred over silently dropping their retries.
	failedActs, err := s.db.GetFailedActivities(userID)
	if err != nil {
		return 0, 0, 0, 0, 0, false, fmt.Errorf("sync: get failed activities: %w", err)
	}
	failedSet := make(map[string]bool, len(failedActs))
	for _, fa := range failedActs {
		failedSet[fa.GarminActivityID] = true
	}

	var toSync []activityToSync
	queued := make(map[string]bool)

	for _, act := range activities {
		// Check current status in DB.
		status, err := s.db.GetActivityStatus(userID, act.ProviderID)
		if err != nil {
			log.Error("failed to check activity status", "activity_id", act.ProviderID, "error", err)
			continue
		}

		switch status {
		case "success":
			// Already synced successfully -- skip.
			skipped++
			continue
		case "permanent_failure":
			// Exhausted retries -- skip.
			skipped++
			continue
		case "no_track_points":
			// Garmin returned a GPX with no trkpt elements (activity
			// recorded without GPS); nothing to upload. Don't retry.
			skipped++
			continue
		case "failed":
			// Eligible for retry only if in the failedSet (retry_count < 3).
			if !failedSet[act.ProviderID] {
				// retry_count >= 3 but not yet marked permanent_failure;
				// treat as exhausted.
				skipped++
				continue
			}
		}

		toSync = append(toSync, activityToSync{
			garminID:     act.ProviderID,
			name:         act.Name,
			actType:      act.Type,
			date:         act.Date.Format("2006-01-02"),
			startTime:    act.StartTime,
			durationSecs: act.DurationSecs,
			startLat:     act.StartLat,
			startLng:     act.StartLng,
			endLat:       act.EndLat,
			endLng:       act.EndLng,
			isRetry:      failedSet[act.ProviderID],
		})
		queued[act.ProviderID] = true
	}

	// Include previously failed activities eligible for retry that were NOT
	// already in the Garmin list (e.g. activities that fell outside the
	// current sync_days window but still deserve a retry). Everything about
	// them comes from synced_activities — including the trip metadata, without
	// which the upload would succeed but no trip could be created.
	for _, fa := range failedActs {
		if queued[fa.GarminActivityID] {
			continue
		}
		toSync = append(toSync, activityToSync{
			garminID:     fa.GarminActivityID,
			name:         fa.ActivityName,
			actType:      fa.ActivityType,
			date:         fa.ActivityDate,
			startTime:    fa.TripMeta.StartTime,
			durationSecs: fa.TripMeta.DurationSecs,
			startLat:     fa.TripMeta.StartLat,
			startLng:     fa.TripMeta.StartLng,
			endLat:       fa.TripMeta.EndLat,
			endLng:       fa.TripMeta.EndLng,
			isRetry:      true,
		})
	}

	found = len(toSync) + skipped

	if len(toSync) == 0 {
		log.Info("no new activities to sync")
		return found, 0, skipped, 0, 0, false, nil
	}

	// 7b. Decrypt EFB credentials.
	efbUser, efbPass, err := s.db.GetEFBCredentials(userID)
	if err != nil {
		return found, 0, skipped, 0, 0, false, fmt.Errorf("sync: get efb credentials: %w", err)
	}

	// Create a fresh EFB session for this user to avoid cookie-jar
	// collisions when multiple workers sync concurrently.
	efbClient := s.newEFBSession()

	// 7c. Login to EFB (once per sync run). From here on the login endpoint
	// has been hit, so every return below reports loggedIn=true — the bulk
	// runner must pace this user regardless of how the rest of the run turns
	// out (success, failure, or every activity skipped as no_track_points).
	if err := efbClient.Login(ctx, efbUser, efbPass); err != nil {
		// EFB rate-limited our IP — transient, do NOT invalidate the
		// user's credentials (they are almost certainly fine; we just
		// hit the portal too often). The wrapped error lets SyncUsers
		// detect this and short-circuit the rest of the bulk run.
		var rl *efb.LoginRateLimitedError
		if errors.As(err, &rl) {
			log.Warn("efb login rate-limited; not invalidating credentials", "body_size", rl.BodySize)
			for _, act := range toSync {
				if recErr := s.db.RecordActivityWithMeta(userID, act.garminID, act.name, act.actType, act.date, "failed", "EFB rate limit, retry later", act.tripMeta()); recErr != nil {
					log.Error("failed to record activity", "activity_id", act.garminID, "error", recErr)
				}
				failed++
			}
			return found, 0, skipped, failed, 0, true, fmt.Errorf("sync: efb login rate-limited: %w", err)
		}

		log.Warn("efb login failed, invalidating credentials", "error", err)
		if invErr := s.db.InvalidateEFBCredentials(userID, err.Error()); invErr != nil {
			log.Error("failed to invalidate efb credentials", "error", invErr)
		}
		// Mark all queued activities as failed.
		for _, act := range toSync {
			if recErr := s.db.RecordActivityWithMeta(userID, act.garminID, act.name, act.actType, act.date, "failed", "efb login failed", act.tripMeta()); recErr != nil {
				log.Error("failed to record activity", "activity_id", act.garminID, "error", recErr)
			}
			failed++
		}
		return found, 0, skipped, failed, 0, true, fmt.Errorf("sync: efb login: %w", err)
	}
	log.Info("efb login successful")

	// Self-heal: login succeeded, so the stored EFB creds are good.
	// No-op when is_valid is already 1; rescues users stuck after a transient failure.
	if revErr := s.db.RevalidateEFBCredentials(userID); revErr != nil {
		log.Warn("failed to revalidate efb credentials", "error", revErr)
	}

	// 7. Process each activity.
	for i, act := range toSync {
		log := log.With("activity_id", act.garminID, "activity_name", act.name)

		// 7a. Download GPX from Garmin.
		gpxData, err := s.garmin.DownloadGPX(ctx, garminCreds, act.garminID)
		if err != nil {
			log.Error("failed to download GPX", "error", err)
			if recErr := s.db.RecordActivityWithMeta(userID, act.garminID, act.name, act.actType, act.date, "failed", err.Error(), act.tripMeta()); recErr != nil {
				log.Error("failed to record activity", "error", recErr)
			}
			if act.isRetry {
				if incErr := s.db.IncrementRetryCount(userID, act.garminID); incErr != nil {
					log.Error("failed to increment retry count", "error", incErr)
				}
				s.checkAndMarkPermanentFailure(userID, act.garminID, log)
			}
			failed++
			continue
		}

		// 7b. Skip activities Garmin returned without any GPS points.
		// EFB's parser rejects empty tracks with a misleading
		// "XML-Fehler" alert; classifying them here turns the silent
		// rejection into a clean skip and stops the 3-retry storm.
		if !garmin.HasTrackPoints(gpxData) {
			log.Info("garmin returned GPX with no track points; skipping upload",
				"gpx_size", len(gpxData),
			)
			if recErr := s.db.RecordActivityWithMeta(userID, act.garminID, act.name, act.actType, act.date, "no_track_points", "Garmin returned a GPX with no track points (activity recorded without GPS)", act.tripMeta()); recErr != nil {
				log.Error("failed to record activity", "error", recErr)
			}
			skipped++
			continue
		}

		// 7d. Upload GPX to EFB.
		filename := fmt.Sprintf("garmin_%s.gpx", act.garminID)
		uploadErr := efbClient.Upload(ctx, gpxData, filename)
		if uploadErr != nil {
			cat := classifyEFBError(uploadErr)
			log.Error("failed to upload GPX to EFB",
				"error", uploadErr,
				"error_category", cat,
			)
			if recErr := s.recordUploadFailure(userID, act, uploadErr); recErr != nil {
				log.Error("failed to record activity", "error", recErr)
			}
			// Suppress retry-count increment on consent_required: it's a
			// user-action gate, not a transient retriable failure, so we
			// don't want activities marked permanent_failure while the
			// banner is still asking the user to consent.
			if act.isRetry && cat != "consent_required" {
				if incErr := s.db.IncrementRetryCount(userID, act.garminID); incErr != nil {
					log.Error("failed to increment retry count", "error", incErr)
				}
				s.checkAndMarkPermanentFailure(userID, act.garminID, log)
			}
			if cat == "consent_required" {
				s.handleConsentRequired(userID, log)
			}
			failed++

			// On session expiry or 5xx, stop this user's sync — remaining
			// uploads would fail identically.
			if cat == "session_expired" || cat == "server_error" {
				log.Warn("EFB non-recoverable error, stopping sync for this user", "error_category", cat)
				reason := fmt.Sprintf("skipped: EFB %s", cat)
				for _, remaining := range toSync[i+1:] {
					if recErr := s.db.RecordActivityWithMeta(userID, remaining.garminID, remaining.name, remaining.actType, remaining.date, "failed", reason, remaining.tripMeta()); recErr != nil {
						log.Error("failed to record activity", "activity_id", remaining.garminID, "error", recErr)
					}
					failed++
				}
				if cat == "session_expired" {
					log.Warn("invalidating EFB credentials due to session expiry")
					if invErr := s.db.InvalidateEFBCredentials(userID, uploadErr.Error()); invErr != nil {
						log.Error("failed to invalidate efb credentials", "error", invErr)
					}
				}
				return found, synced, skipped, failed, tripsCreated, true, fmt.Errorf("sync: EFB %s, aborting: %w", cat, uploadErr)
			}
			continue
		}

		// 7d: Success.
		log.Info("activity uploaded successfully")
		if recErr := s.db.RecordActivityWithMeta(userID, act.garminID, act.name, act.actType, act.date, "success", "", act.tripMeta()); recErr != nil {
			log.Error("failed to record successful activity", "error", recErr)
		}
		// Self-healing for the consent gate: any successful upload proves
		// the user has consented, so clear the flag (idempotent — no-op
		// when not set).
		if clrErr := s.db.ClearEFBConsentRequired(userID); clrErr != nil {
			log.Warn("failed to clear efb consent flag", "error", clrErr)
		}
		synced++

		// 7e: Create trip from the uploaded track (if enabled).
		// Trip creation failure is non-fatal — log and continue.
		//
		// A zero start time means a retry of a row recorded before trip
		// metadata was persisted (migration 0016). Its track is in EFB but
		// no trip can be made, and success is final — say so, because this
		// is the "track uploaded but no Fahrt" signature and nothing else
		// would explain it later.
		if prefs.AutoCreateTrips && act.startTime.IsZero() {
			log.Warn("no start time for trip creation; track uploaded without trip", "is_retry", act.isRetry)
		}
		if prefs.AutoCreateTrips && !act.startTime.IsZero() {
			trackID, findErr := efbClient.FindUnassociatedTrack(ctx, filename)
			if findErr != nil {
				log.Warn("failed to find track for trip creation", "error", findErr)
			} else if trackID == "" {
				log.Warn("track not found on EFB for trip creation", "filename", filename)
			} else {
				// Build enrichment from Rivermap if available and enabled.
				var enrichment *efb.TripEnrichment
				if prefs.EnrichTrips && s.rivermap != nil {
					enrichment = s.buildEnrichment(ctx, act, log)
				}
				if tripErr := s.createTripLoggingDiag(ctx, efbClient, trackID, act, enrichment, log); tripErr != nil {
					log.Warn("failed to create trip from track", "error", tripErr)
				} else {
					log.Info("trip created from track", "track_id", trackID)
					tripsCreated++
				}
			}
		}

		// 7f. Sleep between uploads (be gentle with EFB).
		if i < len(toSync)-1 {
			s.sleepFunc(5*time.Second, 10*time.Second)
		}
	}

	return found, synced, skipped, failed, tripsCreated, true, nil
}

// handleConsentRequired flags the user as needing the EFB v2026.1
// track-usage consent and dispatches a notification email if one
// hasn't been sent in the last ConsentEmailRateLimit window. Failures
// are logged and swallowed — the sync loop must keep going.
func (s *SyncEngine) handleConsentRequired(userID int64, log *slog.Logger) {
	if mErr := s.db.MarkEFBConsentRequired(userID); mErr != nil {
		log.Error("failed to mark efb consent required", "error", mErr)
		return
	}

	if s.mailer == nil {
		return
	}

	_, notifiedAt, err := s.db.GetEFBConsentState(userID)
	if err != nil {
		log.Warn("failed to read efb consent state for rate limit", "error", err)
		return
	}
	now := s.nowFunc()
	if notifiedAt != nil && now.Sub(*notifiedAt) < ConsentEmailRateLimit {
		return // within rate-limit window
	}

	user, err := s.db.GetUserByID(userID)
	if err != nil || user == nil || user.Email == "" {
		log.Warn("cannot send consent email: user lookup failed",
			"error", err)
		return
	}

	if sendErr := s.mailer.Send(
		user.Email,
		i18n.ParseLang(user.PreferredLang),
		"efb_consent",
		map[string]any{"ConsentURL": efbConsentURL},
	); sendErr != nil {
		log.Error("failed to send efb consent email", "error", sendErr)
		return
	}
	if recErr := s.db.RecordEFBConsentNotified(userID, now); recErr != nil {
		log.Warn("failed to record efb consent notified timestamp", "error", recErr)
	}
	log.Info("sent efb consent-required email", "to", user.Email)
}

// recordUploadFailure persists a failed-upload row, populating the
// response_status_code / response_size_bytes / response_body_excerpt
// columns when the error carries them (i.e. a *efb.UploadRejectedError —
// HTTP 200 + no success marker + not a login page).
//
// The body excerpt is stored only for the silent-rejection case because
// that's the only situation where the existing error_message is not
// actionable. For session_expired / network / server_error / Garmin
// download failures the message already carries the cause.
func (s *SyncEngine) recordUploadFailure(userID int64, act activityToSync, uploadErr error) error {
	var rej *efb.UploadRejectedError
	if errors.As(uploadErr, &rej) {
		return s.db.RecordActivityWithResponse(
			userID, act.garminID, act.name, act.actType, act.date,
			"failed", uploadErr.Error(),
			rej.StatusCode, rej.BodySize, rej.BodyExcerpt,
			act.tripMeta(),
		)
	}
	return s.db.RecordActivityWithMeta(
		userID, act.garminID, act.name, act.actType, act.date,
		"failed", uploadErr.Error(), act.tripMeta(),
	)
}

// RecheckEFBConsent logs in with the user's stored EFB credentials and
// runs CheckConsentGate, returning whether the gate is still active.
// Used by the dashboard "I've accepted" button so the user can confirm
// consent without triggering a full sync (and burning the rate limit).
//
// Routes through newEFBSession so dev mode uses the in-process mock and
// production gets a fresh per-call EFBClient with its own cookie jar.
//
// Returns (consentRequired, nil) on a successful check, or (_, err) for
// transport / login failures — the caller decides how to surface those.
func (s *SyncEngine) RecheckEFBConsent(ctx context.Context, userID int64) (bool, error) {
	username, password, err := s.db.GetEFBCredentials(userID)
	if err != nil {
		return false, fmt.Errorf("recheck-consent: get efb credentials: %w", err)
	}

	client := s.newEFBSession()
	if err := client.Login(ctx, username, password); err != nil {
		return false, fmt.Errorf("recheck-consent: efb login: %w", err)
	}

	consentRequired, err := client.CheckConsentGate(ctx)
	if err != nil {
		return false, fmt.Errorf("recheck-consent: check gate: %w", err)
	}
	return consentRequired, nil
}

// DebugUploadResult is the dry-run output of [SyncEngine.DebugUploadOnce]:
// the captured upload attempt for an admin to inspect without mutating any
// DB state.
//
// GPXContentBase64 is populated only when DebugUploadOnce is called with
// includeGPX=true. It is always base64-encoded so the bytes survive JSON
// transit even when EFB's rejection turns out to be an encoding issue.
// GPXTruncated reports whether the captured bytes were clipped to fit
// MaxDebugGPXBytes; GPXSizeBytes always reports the full Garmin-side size.
type DebugUploadResult struct {
	UserID           int64               `json:"user_id"`
	GarminActivityID string              `json:"garmin_activity_id"`
	GPXSizeBytes     int                 `json:"gpx_size_bytes"`
	GPXContentBase64 string              `json:"gpx_content_base64,omitempty"`
	GPXTruncated     bool                `json:"gpx_truncated,omitempty"`
	Upload           DebugUploadResponse `json:"upload"`
	// TripForm is populated when DebugUploadOnce is called with
	// includeTripForm=true and the upload succeeded: the page EFB renders
	// after clicking the track's "Fahrt neu anlegen" button. The form is
	// not submitted, but the click itself is a request EFB may act on —
	// see DebugTripForm.StillUnassociated.
	TripForm *DebugTripForm `json:"trip_form,omitempty"`
}

// DebugTripForm captures EFB's raw answer to the track click for the admin
// debug path, so an operator can see why a track never becomes a trip
// (no form at all, or a form missing something the save needs). Body is
// capped to MaxDebugTripFormBytes.
type DebugTripForm struct {
	// TrackID is the EFB track the form was opened for; empty, with Note
	// saying why, when no unassociated track could be located.
	TrackID       string `json:"track_id"`
	Note          string `json:"note,omitempty"`
	RequestURL    string `json:"request_url,omitempty"`
	FinalURL      string `json:"final_url,omitempty"`
	StatusCode    int    `json:"status_code,omitempty"`
	ResponseBody  string `json:"response_body,omitempty"`
	BodySizeBytes int    `json:"body_size_bytes,omitempty"`
	Truncated     bool   `json:"truncated,omitempty"`
	HasForm       bool   `json:"has_form"`
	IsLoginPage   bool   `json:"is_login_page"`
	// FormFields is what a save would submit before the times are filled
	// in, each value capped at MaxDebugFormFieldBytes. A select with no
	// options (e.g. no water offered) has no entry.
	FormFields map[string][]string `json:"form_fields,omitempty"`
	// StillUnassociated reports whether the tracks page still offers
	// "Fahrt neu anlegen" for the track after the click. False means the
	// click alone made EFB attach something (a draft trip) to the track,
	// and the sync will no longer create a trip for it. Nil when the
	// re-check could not be made; Note then says why.
	StillUnassociated *bool `json:"still_unassociated,omitempty"`
}

// DebugUploadResponse mirrors [efb.RawUploadResult] for JSON serialisation.
// Body is capped to MaxDebugBodyBytes; Truncated indicates whether the
// original response was larger.
type DebugUploadResponse struct {
	RequestURL            string      `json:"request_url"`
	StatusCode            int         `json:"status_code"`
	FinalURL              string      `json:"final_url"`
	ResponseHeaders       http.Header `json:"response_headers"`
	ResponseBody          string      `json:"response_body"`
	BodySizeBytes         int         `json:"body_size_bytes"`
	Truncated             bool        `json:"truncated"`
	ContainsSuccessMarker bool        `json:"contains_success_marker"`
	IsLoginPage           bool        `json:"is_login_page"`
}

// MaxDebugBodyBytes caps the response body returned by DebugUploadOnce so
// the JSON payload stays bounded even if EFB hands back a huge page.
const MaxDebugBodyBytes = 64 * 1024

// MaxDebugGPXBytes caps the GPX content returned by DebugUploadOnce when
// includeGPX is true. Typical Garmin kayak GPX files are well under this,
// so truncation should be rare.
const MaxDebugGPXBytes = 1 << 20 // 1 MiB

// MaxDebugTripFormBytes caps the trip-form page returned by DebugUploadOnce
// when includeTripForm is true. Larger than MaxDebugBodyBytes because the
// page may carry the track itself ahead of the fields we want to read.
const MaxDebugTripFormBytes = 256 * 1024

// MaxDebugFormFieldBytes caps each value in DebugTripForm.FormFields, so a
// hidden field carrying the whole track cannot defeat the body cap.
const MaxDebugFormFieldBytes = 1024

// DebugUploadOnce performs a one-shot upload attempt for an admin debug
// session. It logs in with the user's stored EFB credentials, downloads
// the requested Garmin activity, performs the upload, and returns the
// raw response. It does NOT update synced_activities, sync_runs, or any
// other state — the call is purely diagnostic.
//
// If garminID is empty the most recent activity in the user's default
// SyncDays window is used. Returns an error when login or GPX download
// fails; HTTP-level outcomes (any status, including silent rejection)
// are returned as a non-nil result with err == nil.
//
// When includeGPX is true the returned result also carries the downloaded
// GPX bytes (base64-encoded, capped at MaxDebugGPXBytes) so an operator
// can inspect what Garmin emitted side-by-side with EFB's rejection.
//
// When includeTripForm is true and the upload succeeded, the result also
// carries the page EFB renders for the track's "Fahrt neu anlegen" button.
// The form is fetched but not submitted. That click is still a POST to the
// user's real EFB account: if EFB reacts to it by attaching a draft trip,
// the track stops being eligible for automatic trip creation. The result's
// StillUnassociated says whether that happened.
func (s *SyncEngine) DebugUploadOnce(ctx context.Context, userID int64, garminID string, includeGPX, includeTripForm bool) (*DebugUploadResult, error) {
	user, err := s.db.GetUserByID(userID)
	if err != nil {
		return nil, fmt.Errorf("debug-upload: get user: %w", err)
	}
	if user == nil {
		return nil, fmt.Errorf("debug-upload: user %d not found", userID)
	}

	garminEmail, garminPass, err := s.db.GetGarminCredentials(userID)
	if err != nil {
		return nil, fmt.Errorf("debug-upload: get garmin credentials: %w", err)
	}
	tokenDir := filepath.Join(s.tokenStoreBase, fmt.Sprintf("%d", userID))
	if err := os.MkdirAll(tokenDir, 0700); err != nil {
		s.logger.Warn("debug-upload: create garmin token store", "user_id", userID, "error", err)
	}
	garminCreds := garmin.GarminCredentials{
		Email:          garminEmail,
		Password:       garminPass,
		TokenStorePath: tokenDir,
	}

	// Resolve garminID: if not provided, pick the most recent activity in
	// the user's default sync window.
	if garminID == "" {
		end := time.Now()
		start := end.AddDate(0, 0, -user.SyncDays)
		acts, _, err := s.garmin.ListActivities(ctx, garminCreds, start, end, garmin.ListOptions{
			MatchByName:  user.MatchByName,
			NameKeywords: user.NameKeywords,
		})
		if err != nil {
			return nil, fmt.Errorf("debug-upload: list activities: %w", err)
		}
		if len(acts) == 0 {
			return nil, fmt.Errorf("debug-upload: no garmin activities in window %s..%s",
				start.Format("2006-01-02"), end.Format("2006-01-02"))
		}
		// ListActivities returns newest-first by Garmin convention.
		garminID = acts[0].ProviderID
	}

	gpxData, err := s.garmin.DownloadGPX(ctx, garminCreds, garminID)
	if err != nil {
		return nil, fmt.Errorf("debug-upload: download GPX %q: %w", garminID, err)
	}

	efbUser, efbPass, err := s.db.GetEFBCredentials(userID)
	if err != nil {
		return nil, fmt.Errorf("debug-upload: get efb credentials: %w", err)
	}

	efbClient := s.newEFBSession()
	if err := efbClient.Login(ctx, efbUser, efbPass); err != nil {
		return nil, fmt.Errorf("debug-upload: efb login: %w", err)
	}

	rawClient, ok := efbClient.(rawUploader)
	if !ok {
		return nil, fmt.Errorf("debug-upload: efb provider does not support raw upload")
	}

	filename := fmt.Sprintf("garmin_%s.gpx", garminID)
	raw, err := rawClient.UploadRaw(ctx, gpxData, filename)
	if err != nil {
		return nil, fmt.Errorf("debug-upload: upload: %w", err)
	}

	truncated := len(raw.Body) > MaxDebugBodyBytes
	body := efb.TruncateUTF8(raw.Body, MaxDebugBodyBytes)

	var gpxB64 string
	var gpxTruncated bool
	if includeGPX {
		clipped := gpxData
		if len(clipped) > MaxDebugGPXBytes {
			clipped = clipped[:MaxDebugGPXBytes]
			gpxTruncated = true
		}
		gpxB64 = base64.StdEncoding.EncodeToString(clipped)
	}

	result := &DebugUploadResult{
		UserID:           userID,
		GarminActivityID: garminID,
		GPXSizeBytes:     len(gpxData),
		GPXContentBase64: gpxB64,
		GPXTruncated:     gpxTruncated,
		Upload: DebugUploadResponse{
			RequestURL:            raw.RequestURL,
			StatusCode:            raw.StatusCode,
			FinalURL:              raw.FinalURL,
			ResponseHeaders:       raw.Header,
			ResponseBody:          body,
			BodySizeBytes:         raw.BodySize,
			Truncated:             truncated,
			ContainsSuccessMarker: raw.ContainsSuccessMarker,
			IsLoginPage:           raw.IsLoginPage,
		},
	}

	// Only meaningful once the track is on EFB, i.e. after a successful
	// upload (which includes EFB's "already stored" duplicate answer).
	if includeTripForm && raw.ContainsSuccessMarker {
		result.TripForm = s.debugFetchTripForm(ctx, efbClient, filename)
	}

	return result, nil
}

// debugFetchTripForm locates the just-uploaded track, fetches its
// trip-creation form, and re-reads the tracks page to see whether the click
// changed the track's state. Errors are folded into the returned struct's
// Note rather than failing the whole debug call — the upload result is
// still worth returning.
func (s *SyncEngine) debugFetchTripForm(ctx context.Context, efbClient efb.EFBProvider, filename string) *DebugTripForm {
	trackID, err := efbClient.FindUnassociatedTrack(ctx, filename)
	if err != nil {
		return &DebugTripForm{Note: fmt.Sprintf("find unassociated track: %v", err)}
	}
	if trackID == "" {
		return &DebugTripForm{Note: fmt.Sprintf("no unassociated track found for %q (already has a trip, or not listed)", filename)}
	}

	fetcher, ok := efbClient.(tripFormFetcher)
	if !ok {
		return &DebugTripForm{TrackID: trackID, Note: "efb provider does not support trip-form fetch"}
	}

	form, err := fetcher.FetchTripForm(ctx, trackID)
	if err != nil {
		return &DebugTripForm{TrackID: trackID, Note: fmt.Sprintf("fetch trip form: %v", err)}
	}

	fields := make(map[string][]string, len(form.Fields))
	for name, values := range form.Fields {
		capped := make([]string, len(values))
		for i, v := range values {
			capped[i] = efb.TruncateUTF8([]byte(v), MaxDebugFormFieldBytes)
		}
		fields[name] = capped
	}

	result := &DebugTripForm{
		TrackID:       trackID,
		RequestURL:    form.RequestURL,
		FinalURL:      form.FinalURL,
		StatusCode:    form.StatusCode,
		ResponseBody:  efb.TruncateUTF8(form.Body, MaxDebugTripFormBytes),
		BodySizeBytes: form.BodySize,
		Truncated:     len(form.Body) > MaxDebugTripFormBytes,
		HasForm:       form.HasForm,
		IsLoginPage:   form.IsLoginPage,
		FormFields:    fields,
	}

	after, err := efbClient.FindUnassociatedTrack(ctx, filename)
	if err != nil {
		result.Note = fmt.Sprintf("re-check track after click: %v", err)
		return result
	}
	still := after != ""
	result.StillUnassociated = &still
	return result
}

// rawUploader is the optional interface an [efb.EFBProvider] implements
// when it can return the raw upload response. The production
// *efb.EFBClient satisfies it; mocks in tests can choose to as well.
type rawUploader interface {
	UploadRaw(ctx context.Context, gpxData []byte, filename string) (*efb.RawUploadResult, error)
}

// tripFormFetcher is the optional interface an [efb.EFBProvider] implements
// when it can return the raw trip-creation form. The production
// *efb.EFBClient satisfies it; the mock does not.
type tripFormFetcher interface {
	FetchTripForm(ctx context.Context, trackID string) (*efb.TripFormResult, error)
}

// verboseTripCreator is the optional interface an [efb.EFBProvider]
// implements when it can return a diagnostic of the trip-save response.
// The production *efb.EFBClient satisfies it; the mock does not (it falls
// back to CreateTripFromTrack).
type verboseTripCreator interface {
	CreateTripFromTrackVerbose(ctx context.Context, trackID string, startTime time.Time, durationSecs float64, enrichment *efb.TripEnrichment) (*efb.TripSaveDiagnostic, error)
}

// createTripLoggingDiag creates a trip from an uploaded track. When the EFB
// provider supports it, it captures and logs a diagnostic of the raw EFB
// trip-save response on BOTH success and failure, so we can learn EFB's real
// markers from the logs. The success/failure decision is identical to
// CreateTripFromTrack — this only adds observability.
func (s *SyncEngine) createTripLoggingDiag(ctx context.Context, efbClient efb.EFBProvider, trackID string, act activityToSync, enrichment *efb.TripEnrichment, log *slog.Logger) error {
	vc, ok := efbClient.(verboseTripCreator)
	if !ok {
		return efbClient.CreateTripFromTrack(ctx, trackID, act.startTime, act.durationSecs, enrichment)
	}
	diag, err := vc.CreateTripFromTrackVerbose(ctx, trackID, act.startTime, act.durationSecs, enrichment)
	if diag != nil {
		log.Info("trip save diagnostic",
			"garmin_activity_id", act.garminID,
			"track_id", trackID,
			"classified_success", err == nil,
			"status_code", diag.StatusCode,
			"final_url", diag.FinalURL,
			"body_size", diag.BodySize,
			"page_title", diag.PageTitle,
			"alert_class", diag.AlertClass,
			"summary", diag.Summary,
			"has_begdate", diag.ContainsBegdate,
			"has_speichern", diag.ContainsSpeichern,
			"has_fehler_or_error", diag.ContainsFehlerOrError,
			"has_gespeichert", diag.ContainsGespeichert,
			"has_alert_success", diag.ContainsAlertSuccess,
			"has_alert_danger", diag.ContainsAlertDanger,
			"body_excerpt", diag.BodyExcerpt,
		)
	}
	return err
}

// checkAndMarkPermanentFailure increments the retry count check and marks an
// activity as permanent_failure if it has exceeded 3 retries. The DB's
// GetFailedActivities already filters retry_count < 3, but we proactively mark
// the status so the activity is clearly terminal.
func (s *SyncEngine) checkAndMarkPermanentFailure(userID int64, garminID string, log *slog.Logger) {
	// After IncrementRetryCount, if the activity no longer appears in
	// GetFailedActivities (retry_count >= 3), mark it as permanent_failure.
	failed, err := s.db.GetFailedActivities(userID)
	if err != nil {
		return
	}
	for _, f := range failed {
		if f.GarminActivityID == garminID {
			return // still eligible for retry
		}
	}
	// No longer in failed list => retry_count >= 3, mark permanent.
	if err := s.db.MarkPermanentFailure(userID, garminID); err != nil {
		log.Error("failed to mark permanent failure", "error", err)
	}
}

// buildEnrichment queries the Rivermap client for section and gauge data
// matching the activity's start/end coordinates and time. Returns nil if no
// matching section is found or if the rivermap client is unavailable.
func (s *SyncEngine) buildEnrichment(ctx context.Context, act activityToSync, log *slog.Logger) *efb.TripEnrichment {
	sections := s.rivermap.FindSections(act.startLat, act.startLng, act.endLat, act.endLng)
	if len(sections) == 0 {
		log.Debug("no rivermap section found for activity", "lat", act.startLat, "lng", act.startLng)
		return nil
	}

	// Fetch gauge readings per unique station (deduplicate).
	type gaugeData struct {
		name  string
		level *rivermap.Reading
		flow  *rivermap.Reading
	}
	gaugeCache := map[string]*gaugeData{}

	enrichment := &efb.TripEnrichment{}
	for _, section := range sections {
		se := efb.SectionEnrichment{
			SectionName: section.DisplayName(),
			Grade:       section.Grade,
			SpotGrades:  section.SpotGrades,
		}

		if section.Calibration != nil {
			stationID := section.Calibration.StationID
			if _, ok := gaugeCache[stationID]; !ok {
				level, flow, err := s.rivermap.GetReadingsAt(ctx, stationID, act.startTime)
				if err != nil {
					log.Warn("failed to fetch gauge readings", "station", stationID, "error", err)
					gaugeCache[stationID] = &gaugeData{name: s.rivermap.StationName(stationID)}
				} else {
					gaugeCache[stationID] = &gaugeData{
						name:  s.rivermap.StationName(stationID),
						level: level,
						flow:  flow,
					}
				}
			}

			gd := gaugeCache[stationID]
			se.GaugeName = gd.name
			if gd.level != nil {
				se.GaugeReading = fmt.Sprintf("%.0f %s", gd.level.Value, gd.level.Unit)
			}
			if gd.flow != nil {
				se.GaugeFlow = fmt.Sprintf("%.1f %s", gd.flow.Value, gd.flow.Unit)
			}
			switch section.Calibration.Unit {
			case "m3s", "cfs", "lts":
				if gd.flow != nil {
					se.WaterLevel = rivermap.ClassifyLevel(gd.flow.Value, section.Calibration)
				}
			default:
				if gd.level != nil {
					se.WaterLevel = rivermap.ClassifyLevel(gd.level.Value, section.Calibration)
				}
			}
		}

		enrichment.Sections = append(enrichment.Sections, se)
	}

	return enrichment
}

// UserSyncResult holds the outcome of a single user's sync run, used for
// streaming progress back to callers.
type UserSyncResult struct {
	UserID  int64  `json:"user_id"`
	Email   string `json:"email"`
	Status  string `json:"status"`
	Error   string `json:"error,omitempty"`
	Found   int    `json:"found"`
	Synced  int    `json:"synced"`
	Skipped int    `json:"skipped"`
	Failed  int    `json:"failed"`
	Trips   int    `json:"trips_created"`
}

// SyncAllUsers syncs all eligible users sequentially. It delegates to
// SyncAllUsersProgress with a single worker and no progress callback.
func (s *SyncEngine) SyncAllUsers(ctx context.Context) error {
	return s.SyncAllUsersProgress(ctx, 1, nil)
}

// SyncAllUsersProgress syncs all eligible users using a pool of concurrent
// workers. After each user completes, onProgress is called (if non-nil) with
// the result. The worker count limits concurrency to avoid overloading
// external APIs.
func (s *SyncEngine) SyncAllUsersProgress(ctx context.Context, workers int, onProgress func(UserSyncResult)) error {
	users, err := s.db.GetSyncableUsers()
	if err != nil {
		return fmt.Errorf("sync: get syncable users: %w", err)
	}
	return s.SyncUsers(ctx, users, workers, onProgress)
}

// pacingDelay returns the wait time between users in SyncUsers: interUserPacing
// plus up to 20% random jitter, so the bulk run doesn't drive EFB's per-IP
// counter on a perfectly regular clock. Returns 0 when interUserPacing is 0
// (tests via WithoutSleep or WithInterUserPacing(0)) and skips the jitter when
// the configured pacing is smaller than 5 ns so rand.Int64N never sees 0.
func (s *SyncEngine) pacingDelay() time.Duration {
	if s.interUserPacing <= 0 {
		return 0
	}
	jitter := int64(s.interUserPacing) / 5
	if jitter <= 0 {
		return s.interUserPacing
	}
	return s.interUserPacing + time.Duration(rand.Int64N(jitter))
}

// SyncUsers syncs the given pre-fetched slice of users using a pool of
// concurrent workers. Callers that need the user count up-front (e.g. for
// progress reporting) can fetch via GetSyncableUsers themselves and pass
// the slice in, ensuring the count and the iterated set are consistent.
func (s *SyncEngine) SyncUsers(ctx context.Context, users []database.User, workers int, onProgress func(UserSyncResult)) error {
	if workers < 1 {
		workers = 1
	}

	// Derive a cancellable child context. After the first
	// *efb.LoginRateLimitedError we sleep rateLimitBackoff and resume; if
	// a second rate-limit lands after the sleep, we cancel — the cooldown
	// is then long enough that continuing would just extend it further.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Tracks whether we have already absorbed one EFB rate-limit hit in
	// this run. CAS gives the right semantics under workers > 1: the
	// first worker to hit a rate-limit performs the recovery sleep;
	// subsequent simultaneous rate-limits fall straight through to
	// cancel(), since the cooldown clearly is not lifting in 10 minutes.
	var rateLimitBackoffUsed atomic.Bool

	s.logger.Info("starting sync for all users", "user_count", len(users), "workers", workers)

	// Feed users into a work channel.
	work := make(chan database.User, len(users))
	for _, u := range users {
		work <- u
	}
	close(work)

	// Collect results.
	type indexedResult struct {
		result UserSyncResult
		// garminRejected stays out of UserSyncResult, which is a public
		// JSON shape.
		garminRejected bool
	}
	results := make(chan indexedResult, len(users))

	// Spawn workers.
	var wg stdsync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for user := range work {
				if ctx.Err() != nil {
					return
				}

				log := s.logger.With("user_id", user.ID, "email", user.Email)
				log.Info("syncing user")

				// Process one user inside a recover boundary. A panic deep in
				// doSync (e.g. an unexpected nil in a Garmin/EFB/Rivermap
				// response) would otherwise propagate out of this worker
				// goroutine and crash the whole process — taking down the
				// nightly run and silently abandoning every remaining user.
				// Containing it here marks just that user failed and lets the
				// run continue.
				result, loggedIn, garminRejected := func() (result UserSyncResult, loggedIn, garminRejected bool) {
					result = UserSyncResult{UserID: user.ID, Email: user.Email}
					defer func() {
						if rec := recover(); rec != nil {
							log.Error("sync panicked for user; marking failed and continuing",
								"panic", rec, "stack", string(debug.Stack()))
							result.Status = "failed"
							result.Error = fmt.Sprintf("panic: %v", rec)
							loggedIn = false
							garminRejected = false
						}
					}()

					runID, lgd, syncErr := s.syncUserReportingLogin(ctx, user.ID, "scheduled", SyncOptions{})
					loggedIn = lgd
					garminRejected = errors.Is(syncErr, garmin.ErrGarminLoginRejected)

					// doSync has just marked the connection invalid. Note the
					// email now rather than at the end of the run: after a
					// restart in between, no later run would sync this user
					// and notice.
					if errors.Is(syncErr, garmin.ErrGarminAuth) || errors.Is(syncErr, garmin.ErrGarminMFARequired) {
						if err := s.db.MarkGarminReconnectEmailDue(user.ID); err != nil {
							log.Error("failed to mark garmin reconnect email as due", "error", err)
						}
					}

					if syncErr != nil {
						log.Error("sync failed for user", "error", syncErr, "run_id", runID)
						result.Status = "failed"
						result.Error = syncErr.Error()
						var rl *efb.LoginRateLimitedError
						if errors.As(syncErr, &rl) {
							if rateLimitBackoffUsed.CompareAndSwap(false, true) {
								log.Warn("EFB rate-limit detected; sleeping once before resuming",
									"backoff", s.rateLimitBackoff)
								// Fall through on ctx cancellation rather than
								// returning, so the rate-limited user's result
								// still reaches the bulk-loop counters. The
								// inter-user pacing select below will exit on
								// the same ctx.Done channel.
								select {
								case <-ctx.Done():
								case <-time.After(s.rateLimitBackoff):
								}
							} else {
								log.Warn("EFB rate-limit re-hit after backoff; cancelling remaining users")
								cancel()
							}
						}
					}

					// Read the sync run from DB to get accurate counters.
					if runID > 0 {
						if run, err := s.db.GetSyncRun(runID); err == nil && run != nil {
							result.Found = run.ActivitiesFound
							result.Synced = run.ActivitiesSynced
							result.Skipped = run.ActivitiesSkipped
							result.Failed = run.ActivitiesFailed
							result.Trips = run.TripsCreated
							// Only use DB status when SyncUser succeeded —
							// otherwise keep the "failed" status set above.
							if syncErr == nil {
								result.Status = run.Status
							}
						}
					}
					return result, loggedIn, garminRejected
				}()

				if onProgress != nil {
					onProgress(result)
				}

				results <- indexedResult{result: result, garminRejected: garminRejected}

				// Pace inter-user EFB logins to stay under the
				// portal's per-IP rate limit — but only after a user
				// that actually logged in. Users with nothing new to
				// upload (the common nightly case) return from doSync
				// before any EFB login, so pacing them is pure dead
				// time and makes the bulk run scale with total users
				// rather than active ones. loggedIn is reported by
				// doSync (not inferred from counters, which the
				// post-login no-track-points skip can make ambiguous).
				// Skipped if the run is being cancelled; the top-of-loop
				// ctx check stops a cancelled run promptly even when we
				// don't pace.
				if loggedIn {
					select {
					case <-ctx.Done():
						return
					case <-time.After(s.pacingDelay()):
					}
				}
			}
		}()
	}

	// Wait for all workers to finish, then close results.
	go func() {
		wg.Wait()
		close(results)
	}()

	var totalSynced, totalFailed int
	// attempted can be lower than len(users) when the run is cancelled.
	var attempted int
	var rejected []int64
	for r := range results {
		attempted++
		if r.garminRejected {
			rejected = append(rejected, r.result.UserID)
		}
		if r.result.Status == "failed" {
			totalFailed++
		} else {
			totalSynced++
		}
	}

	s.logger.Info("sync all users finished",
		"total_users", len(users),
		"synced", totalSynced,
		"failed", totalFailed,
	)

	// Also after a cancelled run: the rejections it did see are real. The
	// emails also go out in a run without users, because someone whose email
	// failed last night is no longer among them.
	s.applyGarminRejections(rejected, attempted)
	s.sendDueGarminReconnectEmails()

	// If context was cancelled, report it.
	if ctx.Err() != nil {
		return ctx.Err()
	}

	return nil
}

// garminRejectionsWidespread reports whether so many of the attempted users had
// their Garmin login rejected that Garmin itself is the likely cause.
func garminRejectionsWidespread(rejected, attempted int) bool {
	return rejected >= garminWidespreadMinUsers && rejected*100 >= attempted*garminWidespreadPercent
}

// applyGarminRejections counts a rejected night for each of the given users and
// marks the Garmin connection of those who reached the limit as needing a
// reconnect, with an email due. attempted is the number of users the run got
// to. When rejections are widespread nobody is counted, so that a Garmin-side
// block cannot disconnect many users at once.
//
// Database errors are logged and do not stop the remaining users.
func (s *SyncEngine) applyGarminRejections(rejected []int64, attempted int) {
	if garminRejectionsWidespread(len(rejected), attempted) {
		s.logger.Warn("garmin rejected many saved logins in one run; not counting them",
			"rejected", len(rejected), "attempted", attempted)
		return
	}

	for _, userID := range rejected {
		log := s.logger.With("user_id", userID)

		count, err := s.db.RecordGarminLoginRejected(userID, s.nowFunc(), garminRejectedMinGap)
		if err != nil {
			log.Error("failed to record rejected garmin login", "error", err)
			continue
		}
		if count == 0 {
			// Already counted within the gap, or the credentials are missing
			// or no longer valid.
			continue
		}
		log.Info("garmin rejected the saved login", "nights", count, "limit", garminRejectedNightsLimit)

		// At or above rather than equal, so that a failed invalidation is
		// retried the next night.
		if count < garminRejectedNightsLimit {
			continue
		}
		if err := s.db.InvalidateGarminCredentials(userID, garminReconnectReason); err != nil {
			log.Error("failed to invalidate garmin credentials", "error", err)
			continue
		}
		log.Warn("garmin connection marked as needing a reconnect", "nights", count)
		if err := s.db.MarkGarminReconnectEmailDue(userID); err != nil {
			log.Error("failed to mark garmin reconnect email as due", "error", err)
		}
	}
}

// sendDueGarminReconnectEmails emails every user who still has to be told that
// their Garmin connection is broken. The due flag is cleared only after a
// successful send, so a failed one is retried by the next nightly run.
//
// Errors are logged and do not stop the remaining users.
func (s *SyncEngine) sendDueGarminReconnectEmails() {
	if s.mailer == nil {
		return
	}

	users, err := s.db.UsersDueGarminReconnectEmail()
	if err != nil {
		s.logger.Error("failed to load users due a garmin reconnect email", "error", err)
		return
	}
	if s.baseURL == "" {
		if len(users) > 0 {
			s.logger.Warn("garmin reconnect emails not sent: no base URL configured", "waiting", len(users))
		}
		return
	}
	for _, user := range users {
		log := s.logger.With("user_id", user.ID)

		if err := s.mailer.Send(
			user.Email,
			i18n.ParseLang(user.PreferredLang),
			"garmin_reconnect",
			map[string]any{"SettingsURL": s.baseURL + "/settings/garmin"},
		); err != nil {
			log.Error("failed to send garmin reconnect email", "error", err)
			continue
		}
		log.Info("sent garmin reconnect email")
		if err := s.db.ClearGarminReconnectEmailDue(user.ID); err != nil {
			log.Error("failed to clear due garmin reconnect email", "error", err)
		}
	}
}

// server5xxRe matches the "status 5XX" pattern in EFB error messages, where
// XX are exactly two digits. This is more precise than a plain substring match
// to avoid false positives when EFB returns a 4xx response whose body happens
// to contain the text "status 5". The regexp is compiled once at package
// initialisation and reused on every call to isServer5xxError.
var server5xxRe = regexp.MustCompile(`status 5\d{2}`)

// isServer5xxError checks if an EFB upload error indicates a server-side 5xx
// error by inspecting the error message. The EFB client formats these as
// "efb: upload failed with status 5XX: ...".
func isServer5xxError(err error) bool {
	if err == nil {
		return false
	}
	return server5xxRe.MatchString(err.Error())
}

// classifyEFBError returns a short category string for an EFB error, suitable
// for use as a structured log field. Categories:
//
//	"session_expired"   — the EFB session is invalid (got login page)
//	"server_error"      — EFB returned a 5xx status
//	"consent_required"  — EFB v2026.1 track-usage consent gate active
//	"upload_rejected"   — EFB returned 200 but without the success marker
//	"network"           — connection/timeout error
//	"unknown"           — anything else
//
// "consent_required" must be checked before "upload_rejected" because the
// underlying error string contains both substrings on a consent-gate hit.
func classifyEFBError(err error) string {
	if err == nil {
		return ""
	}
	var rej *efb.UploadRejectedError
	if errors.As(err, &rej) && rej.ConsentRequired {
		return "consent_required"
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "session expired"):
		return "session_expired"
	case isServer5xxError(err):
		return "server_error"
	case strings.Contains(msg, "EFB consent required"):
		return "consent_required"
	case strings.Contains(msg, "upload did not succeed"):
		return "upload_rejected"
	case strings.Contains(msg, "upload request failed"):
		return "network"
	default:
		return "unknown"
	}
}
