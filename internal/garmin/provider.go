// Package garmin provides an abstraction over the Garmin Connect data source,
// allowing the sync engine to retrieve water-sport activities and their GPX
// tracks without depending on a specific implementation (unofficial Python
// library today, official OAuth API in the future).
package garmin

import (
	"context"
	"errors"
	"time"
)

// Sentinel errors returned by GarminProvider implementations.
var (
	// ErrGarminAuth is returned when authentication fails due to wrong
	// credentials.
	ErrGarminAuth = errors.New("garmin: authentication failed")

	// ErrGarminMFARequired is returned when Garmin requires an MFA
	// challenge that cannot be satisfied automatically.
	ErrGarminMFARequired = errors.New("garmin: MFA verification required")

	// ErrGarminUnavailable is returned when Garmin is temporarily blocking
	// connections (rate limiting, CAPTCHA, Cloudflare challenges).  The user
	// cannot do anything about this — it resolves on its own.
	ErrGarminUnavailable = errors.New("garmin: temporarily unavailable")

	// ErrGarminLoginRejected is returned when the cached token was refused and
	// the fallback sign-in ran out of strategies.  It always accompanies
	// ErrGarminUnavailable, and one occurrence is not proof of bad
	// credentials: a Garmin block can look the same for a night.
	ErrGarminLoginRejected = errors.New("garmin: saved login no longer accepted")
)

// GarminCredentials holds the authentication material and optional token
// cache location for a single Garmin Connect account.
type GarminCredentials struct {
	// Email is the Garmin Connect account email address.
	Email string

	// Password is the Garmin Connect account password.
	Password string

	// TokenStorePath is the directory where cached authentication tokens are
	// persisted between runs, e.g. /data/garmin_tokens/42/.  An empty string
	// means no caching.
	TokenStorePath string
}

// ListOptions are per-call preferences for ListActivities. Zero value
// reproduces the strict-filter behaviour (water-sport typeKey / parent
// id 228 only).
type ListOptions struct {
	// MatchByName, when true, also accepts activities whose Garmin
	// activityName contains a water-sport keyword AND that sit under
	// the generic-fitness parent (parent_type_id=17). Off by default;
	// driven by users.match_by_name.
	MatchByName bool

	// NameKeywords are the user's own words (users.name_keywords) that
	// extend the built-in keyword list of the name fallback. They are
	// forwarded to the script only when MatchByName is true, and the
	// script applies the same parent_type_id=17 guard to them.
	NameKeywords []string
}

// ListDiagnostics carries observational data from a ListActivities call
// that is useful for logging and operator-facing dashboards but is not
// part of the (filtered) activity result. Implementations may return a
// zero value if they cannot produce diagnostics — callers must tolerate
// that.
type ListDiagnostics struct {
	// RawCount is the total number of activities returned by Garmin
	// before any water-sport filtering, regardless of type.
	RawCount int

	// TypeKeysSeen is the de-duplicated set of `typeKey` strings
	// observed before filtering, in alphabetical order. Used to
	// surface "we saw cycling/running/other but no kayaking" hints to
	// the user when a sync produces zero matching activities.
	TypeKeysSeen []string

	// NameMatchedCount is the number of activities that were accepted
	// *only* via the opt-in name-based fallback (ListOptions.MatchByName)
	// — i.e. they failed the strict water-sport filter but their name
	// contained a keyword and they sat under parent_type_id=17. Useful
	// for telling users "your last sync recovered 2 mis-tagged activities;
	// you should retag them in Garmin Connect for cleaner data".
	// Always 0 when MatchByName was off.
	NameMatchedCount int
}

// Activity represents a single water-sport activity retrieved from Garmin
// Connect.
type Activity struct {
	// ProviderID is the opaque activity identifier assigned by Garmin
	// (typically the numeric activity ID, represented as a string for
	// provider-independence).
	ProviderID string

	// Name is the human-readable name of the activity.
	Name string

	// Type is the Garmin activity type key (e.g. kayaking_v2, paddling_v2,
	// rowing_v2).  Filtering is done by parentTypeId in the Python script,
	// so any water_sports subtype (parentTypeId 228) may appear here —
	// including sailing, surfing and motorboating.
	Type string

	// ParentTypeID is Garmin's parent category id for Type, e.g. 228 for
	// Water Sports.  Carried through so the sync engine can classify an
	// activity whose typeKey postdates garmin.categoryPrefixes; see
	// [CategoryForActivity].  Zero when Garmin omitted it.
	ParentTypeID int

	// Date is the local start date of the activity (date only, no time component).
	Date time.Time

	// StartTime is the full local start time of the activity (date + time).
	StartTime time.Time

	// StartLat is the latitude of the activity starting point (WGS-84 degrees).
	StartLat float64
	// StartLng is the longitude of the activity starting point (WGS-84 degrees).
	StartLng float64

	// EndLat is the latitude of the activity ending point (WGS-84 degrees).
	EndLat float64
	// EndLng is the longitude of the activity ending point (WGS-84 degrees).
	EndLng float64

	// DurationSecs is the total elapsed duration of the activity in seconds.
	DurationSecs float64

	// DistanceM is the total distance covered during the activity in metres.
	DistanceM float64
}

// GarminProvider is the interface that wraps Garmin Connect access.
// Implementations must be safe for concurrent use by multiple goroutines.
type GarminProvider interface {
	// ListActivities returns all water-sport activities for the given account
	// that fall within the half-open interval [start, end), plus diagnostic
	// counts (raw pre-filter total, typeKeys seen) that are useful for
	// logging when nothing matched. opts controls per-call filter
	// preferences (e.g. name-based fallback). Zero ListOptions preserves
	// the strict water-sport filter.
	ListActivities(ctx context.Context, creds GarminCredentials, start, end time.Time, opts ListOptions) ([]Activity, ListDiagnostics, error)

	// ListActivitiesRaw returns *every* activity Garmin reports for the
	// account, with no water-sport filtering applied. It is intended for
	// operator-only diagnostic use (e.g. answering "what activity types
	// does this user have?" when a feedback ticket reports no imports).
	// Implementations should not call this on the sync hot path.
	ListActivitiesRaw(ctx context.Context, creds GarminCredentials, days int) ([]Activity, ListDiagnostics, error)

	// DownloadGPX returns the raw GPX bytes for the activity identified by
	// activityID (the value of Activity.ProviderID).
	DownloadGPX(ctx context.Context, creds GarminCredentials, activityID string) ([]byte, error)

	// ValidateCredentials verifies that the supplied credentials are accepted
	// by Garmin Connect.  It returns ErrGarminAuth when the credentials are
	// wrong and ErrGarminMFARequired when an interactive challenge is needed.
	ValidateCredentials(ctx context.Context, creds GarminCredentials) error

	// ValidateWithMFA starts an interactive credential validation that
	// supports MFA.  It returns "ok" when credentials are accepted without
	// MFA, or "needs_mfa" when the user must supply an MFA code via
	// CompleteMFA.
	ValidateWithMFA(ctx context.Context, userID int64, creds GarminCredentials) (string, error)

	// CompleteMFA sends the MFA code to complete a previously started
	// interactive validation.  On success it returns the credentials passed
	// to the matching ValidateWithMFA; on error, the zero value.  Returns
	// ErrGarminMFARequired when the code is not accepted, and
	// ErrGarminUnavailable when Garmin does not answer in time or the new
	// tokens cannot be stored.
	CompleteMFA(userID int64, code string) (GarminCredentials, error)

	// HasMFASession reports whether an active MFA session exists for the
	// given user.
	HasMFASession(userID int64) bool
}
