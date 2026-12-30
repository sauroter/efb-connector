package database

import (
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// testKey is a 32-byte AES key used in all tests.
var testKey = []byte("12345678901234567890123456789012")

// openTestDB opens an in-memory SQLite database with migrations applied and
// returns it together with a cleanup function.
func openTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(":memory:", testKey)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// ──────────────────────────────────────────────
// Migration tests
// ──────────────────────────────────────────────

func TestOpen_MigrationsRun(t *testing.T) {
	db := openTestDB(t)

	// Verify all expected tables exist.
	tables := []string{
		"users", "magic_links", "sessions",
		"garmin_credentials", "efb_credentials",
		"synced_activities", "sync_runs", "migrations",
	}
	for _, tbl := range tables {
		var count int
		err := db.db.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, tbl,
		).Scan(&count)
		if err != nil || count == 0 {
			t.Errorf("expected table %q to exist", tbl)
		}
	}
}

func TestOpen_MigrationsIdempotent(t *testing.T) {
	db := openTestDB(t)

	// Running migrations again on the same DB should be a no-op.
	if err := db.runMigrations(); err != nil {
		t.Fatalf("second runMigrations: %v", err)
	}
}

// openDBBeforeMigration returns a DB with only the first idx migrations
// applied, so a single migration can be exercised against realistic
// pre-migration rows.
func openDBBeforeMigration(t *testing.T, idx int) *DB {
	t.Helper()

	sqlDB, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	// One connection, or ":memory:" hands out a different empty database.
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.Close() })

	d := &DB{db: sqlDB, encryptionKey: testKey}
	if _, err := d.db.Exec(`CREATE TABLE IF NOT EXISTS migrations (
		id         INTEGER PRIMARY KEY,
		applied_at TEXT NOT NULL DEFAULT (datetime('now'))
	)`); err != nil {
		t.Fatalf("create migrations table: %v", err)
	}
	for i := range idx {
		if err := d.applyMigration(i, migrations[i]); err != nil {
			t.Fatalf("migration %d: %v", i, err)
		}
	}
	return d
}

// A migration's schema change and its bookkeeping row must commit together.
// If recording the id fails, the schema change has to roll back too —
// otherwise a crash between the two leaves the migration applied but
// unrecorded, and the next start re-runs it.
func TestApplyMigration_RecordAndSchemaAreAtomic(t *testing.T) {
	d := openDBBeforeMigration(t, len(migrations))

	// Pre-occupy the id so the bookkeeping INSERT hits the primary key.
	if _, err := d.db.Exec(`INSERT INTO migrations (id) VALUES (9999)`); err != nil {
		t.Fatalf("pre-insert migration id: %v", err)
	}

	if err := d.applyMigration(9999, "CREATE TABLE atomic_probe (id INTEGER);\n"); err == nil {
		t.Fatal("applyMigration: expected error recording a duplicate id, got nil")
	}

	var n int
	if err := d.db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'atomic_probe'`,
	).Scan(&n); err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	if n != 0 {
		t.Fatal("atomic_probe exists: schema change committed although recording the migration failed")
	}
}

func TestApplyMigration_RecordsID(t *testing.T) {
	d := openDBBeforeMigration(t, len(migrations))

	if err := d.applyMigration(9998, "CREATE TABLE record_probe (id INTEGER);\n"); err != nil {
		t.Fatalf("applyMigration: %v", err)
	}

	var n int
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM migrations WHERE id = 9998`).Scan(&n); err != nil {
		t.Fatalf("query migrations: %v", err)
	}
	if n != 1 {
		t.Fatalf("migrations rows with id 9998 = %d, want 1", n)
	}
}

// Migration 0014 inverts the activity-type filter from an exclusion list to a
// selection list. Nobody's imports may change as a result: whatever a user had
// not excluded must come out selected, and the categories introduced with the
// migration (sailing and friends) must arrive switched on.
func TestMigration0014_BackfillsSelectionFromExclusions(t *testing.T) {
	const migration0014 = 13 // slice index; migration 0013 is index 12

	db := openDBBeforeMigration(t, migration0014)

	cases := []struct {
		email    string
		excluded string
		want     []string
	}{
		{
			// Never touched the setting — the overwhelming majority. Comes out
			// with the paddle sports and the catch-all; sailing, windsurf,
			// surfing and motorboat are NOT backfilled, which is what stops
			// them syncing on deploy.
			email:    "untouched@example.com",
			excluded: `[]`,
			want:     []string{"kayak", "canoe", "paddle", "sup", "rowing", "whitewater", "other_water"},
		},
		{
			// The Wanderfahrerabzeichen case from migration 0013: an explicit
			// exclusion must survive the model change.
			email:    "no-rowing@example.com",
			excluded: `["rowing"]`,
			want:     []string{"kayak", "canoe", "paddle", "sup", "whitewater", "other_water"},
		},
		{
			// Excluded every category the old model knew about. They keep only
			// the catch-all — and notably stop receiving sailing, which the old
			// model was uploading to them all along because an unrecognised
			// typeKey had no category to be excluded by.
			email:    "nothing@example.com",
			excluded: `["kayak","canoe","paddle","sup","rowing","whitewater"]`,
			want:     []string{"other_water"},
		},
		{
			// Unparseable value: json_each() would raise and abort the whole
			// migration, which fails Open and stops the server booting. The
			// guard must degrade it to "excluded nothing".
			email:    "corrupt@example.com",
			excluded: `not json at all`,
			want:     []string{"kayak", "canoe", "paddle", "sup", "rowing", "whitewater", "other_water"},
		},
		{
			// Empty string is the other shape SQLite will hand back if a row
			// ever escaped the NOT NULL DEFAULT.
			email:    "empty@example.com",
			excluded: ``,
			want:     []string{"kayak", "canoe", "paddle", "sup", "rowing", "whitewater", "other_water"},
		},
		{
			// Valid JSON, wrong shape — json_valid() alone lets this through
			// and json_each yields a SQL NULL, turning NOT IN into NULL for
			// every key and backfilling an EMPTY selection. That silently
			// kills the user's imports, so it must fail open like the rest.
			email:    "null@example.com",
			excluded: `null`,
			want:     []string{"kayak", "canoe", "paddle", "sup", "rowing", "whitewater", "other_water"},
		},
		{
			// Same trap one level in: an array *containing* null.
			email:    "null-elem@example.com",
			excluded: `[null]`,
			want:     []string{"kayak", "canoe", "paddle", "sup", "rowing", "whitewater", "other_water"},
		},
		{
			// A JSON object is valid but not an array.
			email:    "object@example.com",
			excluded: `{"rowing":true}`,
			want:     []string{"kayak", "canoe", "paddle", "sup", "rowing", "whitewater", "other_water"},
		},
		{
			// Nulls mixed with real exclusions: the real ones must still apply.
			email:    "null-mixed@example.com",
			excluded: `["rowing",null]`,
			want:     []string{"kayak", "canoe", "paddle", "sup", "whitewater", "other_water"},
		},
	}

	for _, tc := range cases {
		if _, err := db.db.Exec(
			`INSERT INTO users (email, excluded_activity_types) VALUES (?, ?)`,
			tc.email, tc.excluded,
		); err != nil {
			t.Fatalf("insert %s: %v", tc.email, err)
		}
	}

	if err := db.runMigrations(); err != nil {
		t.Fatalf("runMigrations: %v", err)
	}

	for _, tc := range cases {
		var raw string
		if err := db.db.QueryRow(
			`SELECT selected_activity_types FROM users WHERE email = ?`, tc.email,
		).Scan(&raw); err != nil {
			t.Fatalf("select %s: %v", tc.email, err)
		}
		got := decodeSelectedCategories(raw)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: selected = %v, want %v", tc.email, got, tc.want)
		}
	}
}

func TestOpen_InvalidKeyLength(t *testing.T) {
	_, err := Open(":memory:", []byte("tooshort"))
	if err == nil {
		t.Fatal("expected error for short key, got nil")
	}
}

// ──────────────────────────────────────────────
// User tests
// ──────────────────────────────────────────────

func TestCreateUser(t *testing.T) {
	db := openTestDB(t)

	u, err := db.CreateUser("alice@example.com")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if u.ID == 0 {
		t.Error("expected non-zero ID")
	}
	if u.Email != "alice@example.com" {
		t.Errorf("email = %q", u.Email)
	}
	if !u.IsActive {
		t.Error("expected is_active = true by default")
	}
	if !u.SyncEnabled {
		t.Error("expected sync_enabled = true by default")
	}
	if u.SyncDays != 3 {
		t.Errorf("sync_days = %d, want 3", u.SyncDays)
	}
	if !u.AutoCreateTrips {
		t.Error("expected auto_create_trips = true by default (CreateUser sets it explicitly)")
	}
}

func TestCreateUser_DuplicateEmail(t *testing.T) {
	db := openTestDB(t)

	if _, err := db.CreateUser("dup@example.com"); err != nil {
		t.Fatalf("first CreateUser: %v", err)
	}
	if _, err := db.CreateUser("dup@example.com"); err == nil {
		t.Fatal("expected error on duplicate email, got nil")
	}
}

func TestUser_AutoCreateTrips_ReadWrite(t *testing.T) {
	db := openTestDB(t)

	u, err := db.CreateUser("autotrips@example.com")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if !u.AutoCreateTrips {
		t.Fatal("expected AutoCreateTrips = true after creation (recommended onboarding default)")
	}

	// Disable auto_create_trips via direct SQL UPDATE and confirm round-trip.
	if _, err := db.db.Exec(`UPDATE users SET auto_create_trips = 0 WHERE id = ?`, u.ID); err != nil {
		t.Fatalf("UPDATE auto_create_trips: %v", err)
	}

	got, err := db.GetUserByID(u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if got == nil {
		t.Fatal("expected user, got nil")
	}
	if got.AutoCreateTrips {
		t.Error("expected AutoCreateTrips = false after UPDATE")
	}
}

func TestGetUserByEmail_NotFound(t *testing.T) {
	db := openTestDB(t)

	u, err := db.GetUserByEmail("nobody@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail: %v", err)
	}
	if u != nil {
		t.Errorf("expected nil user, got %+v", u)
	}
}

func TestGetUserByEmail_Found(t *testing.T) {
	db := openTestDB(t)

	want, _ := db.CreateUser("bob@example.com")
	got, err := db.GetUserByEmail("bob@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail: %v", err)
	}
	if got == nil {
		t.Fatal("expected user, got nil")
	}
	if got.ID != want.ID {
		t.Errorf("ID = %d, want %d", got.ID, want.ID)
	}
}

func TestGetUserByID_NotFound(t *testing.T) {
	db := openTestDB(t)

	u, err := db.GetUserByID(9999)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if u != nil {
		t.Errorf("expected nil, got %+v", u)
	}
}

func TestDeleteUser(t *testing.T) {
	db := openTestDB(t)

	u, _ := db.CreateUser("todelete@example.com")
	if err := db.DeleteUser(u.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}

	got, _ := db.GetUserByID(u.ID)
	if got != nil {
		t.Error("user should be gone after delete")
	}
}

func TestGetSyncableUsers(t *testing.T) {
	db := openTestDB(t)

	// Create two users; only one gets both valid credentials.
	u1, _ := db.CreateUser("sync1@example.com")
	u2, _ := db.CreateUser("sync2@example.com")

	// u1 gets both credential sets.
	_ = db.SaveGarminCredentials(u1.ID, "g@garmin.com", "gpass")
	_ = db.SaveEFBCredentials(u1.ID, "efbuser", "efbpass")

	// u2 gets only Garmin credentials.
	_ = db.SaveGarminCredentials(u2.ID, "g2@garmin.com", "gpass2")

	users, err := db.GetSyncableUsers()
	if err != nil {
		t.Fatalf("GetSyncableUsers: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("expected 1 syncable user, got %d", len(users))
	}
	if users[0].ID != u1.ID {
		t.Errorf("wrong user returned: %d", users[0].ID)
	}
}

// ──────────────────────────────────────────────
// Credential tests
// ──────────────────────────────────────────────

func TestGarminCredentials_RoundTrip(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("garmin@example.com")

	const wantEmail = "me@garmin.com"
	const wantPass = "s3cr3t"

	if err := db.SaveGarminCredentials(u.ID, wantEmail, wantPass); err != nil {
		t.Fatalf("SaveGarminCredentials: %v", err)
	}

	email, pass, err := db.GetGarminCredentials(u.ID)
	if err != nil {
		t.Fatalf("GetGarminCredentials: %v", err)
	}
	if email != wantEmail {
		t.Errorf("email = %q, want %q", email, wantEmail)
	}
	if pass != wantPass {
		t.Errorf("password mismatch")
	}
}

func TestGarminCredentials_Upsert(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("garmin_upsert@example.com")

	_ = db.SaveGarminCredentials(u.ID, "old@g.com", "old")
	_ = db.SaveGarminCredentials(u.ID, "new@g.com", "new")

	email, pass, err := db.GetGarminCredentials(u.ID)
	if err != nil {
		t.Fatalf("GetGarminCredentials: %v", err)
	}
	if email != "new@g.com" || pass != "new" {
		t.Errorf("upsert did not update: email=%q pass=%q", email, pass)
	}
}

func TestGarminCredentials_Delete(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("garmin_del@example.com")

	_ = db.SaveGarminCredentials(u.ID, "e@g.com", "p")
	if err := db.DeleteGarminCredentials(u.ID); err != nil {
		t.Fatalf("DeleteGarminCredentials: %v", err)
	}

	_, _, err := db.GetGarminCredentials(u.ID)
	if err == nil {
		t.Error("expected error after delete, got nil")
	}
}

func TestGarminCredentials_Invalidate(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("garmin_inv@example.com")

	_ = db.SaveGarminCredentials(u.ID, "e@g.com", "p")
	if err := db.InvalidateGarminCredentials(u.ID, "bad password"); err != nil {
		t.Fatalf("InvalidateGarminCredentials: %v", err)
	}

	users, _ := db.GetSyncableUsers()
	for _, su := range users {
		if su.ID == u.ID {
			t.Error("invalidated user should not appear in syncable users")
		}
	}
}

func TestEFBCredentials_RoundTrip(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("efb@example.com")

	if err := db.SaveEFBCredentials(u.ID, "efbuser", "efbpass"); err != nil {
		t.Fatalf("SaveEFBCredentials: %v", err)
	}

	uname, pass, err := db.GetEFBCredentials(u.ID)
	if err != nil {
		t.Fatalf("GetEFBCredentials: %v", err)
	}
	if uname != "efbuser" || pass != "efbpass" {
		t.Errorf("got uname=%q pass=%q", uname, pass)
	}
}

func TestEFBCredentials_Delete(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("efb_del@example.com")

	_ = db.SaveEFBCredentials(u.ID, "u", "p")
	if err := db.DeleteEFBCredentials(u.ID); err != nil {
		t.Fatalf("DeleteEFBCredentials: %v", err)
	}

	_, _, err := db.GetEFBCredentials(u.ID)
	if err == nil {
		t.Error("expected error after delete, got nil")
	}
}

func TestEFBCredentials_Invalidate(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("efb_inv@example.com")

	_ = db.SaveEFBCredentials(u.ID, "u", "p")
	if err := db.InvalidateEFBCredentials(u.ID, "bad creds"); err != nil {
		t.Fatalf("InvalidateEFBCredentials: %v", err)
	}

	users, _ := db.GetSyncableUsers()
	for _, su := range users {
		if su.ID == u.ID {
			t.Error("invalidated efb user should not appear in syncable users")
		}
	}
}

func TestGarminCredentials_Revalidate(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("garmin_rev@example.com")
	_ = db.SaveGarminCredentials(u.ID, "e@g.com", "p")
	_ = db.SaveEFBCredentials(u.ID, "u", "p")
	_ = db.InvalidateGarminCredentials(u.ID, "transient")

	if err := db.RevalidateGarminCredentials(u.ID); err != nil {
		t.Fatalf("RevalidateGarminCredentials: %v", err)
	}

	valid, err := db.GetGarminCredentialsValid(u.ID)
	if err != nil || !valid {
		t.Fatalf("expected valid=true after revalidate, got valid=%v err=%v", valid, err)
	}

	users, _ := db.GetSyncableUsers()
	found := false
	for _, su := range users {
		if su.ID == u.ID {
			found = true
		}
	}
	if !found {
		t.Error("revalidated garmin user should reappear in syncable users")
	}
}

// recordRejected calls RecordGarminLoginRejected with a 12h gap and fails the
// test on error.
func recordRejected(t *testing.T, db *DB, userID int64, at time.Time) int {
	t.Helper()
	count, err := db.RecordGarminLoginRejected(userID, at, 12*time.Hour)
	if err != nil {
		t.Fatalf("RecordGarminLoginRejected: %v", err)
	}
	return count
}

// The nightly run can be kicked several times in one night, so only calls at
// least minGap apart count.
func TestRecordGarminLoginRejected_CountsOncePerGap(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("rejected_gap@example.com")
	_ = db.SaveGarminCredentials(u.ID, "e@g.com", "p")
	t0 := time.Date(2026, 3, 1, 2, 0, 0, 0, time.UTC)

	for _, step := range []struct {
		after time.Duration
		want  int
	}{
		{0, 1},
		{time.Hour, 0},
		{24 * time.Hour, 2},
		{48 * time.Hour, 3},
		// Exactly minGap after the last counted call still counts.
		{60 * time.Hour, 4},
	} {
		if got := recordRejected(t, db, u.ID, t0.Add(step.after)); got != step.want {
			t.Errorf("count at t0+%v = %d, want %d", step.after, got, step.want)
		}
	}
}

func TestRecordGarminLoginRejected_ResetBySuccessOrReconnect(t *testing.T) {
	cases := []struct {
		name  string
		reset func(t *testing.T, db *DB, userID int64)
	}{
		{"RevalidateGarminCredentials", func(t *testing.T, db *DB, userID int64) {
			if err := db.RevalidateGarminCredentials(userID); err != nil {
				t.Fatalf("RevalidateGarminCredentials: %v", err)
			}
			if valid, err := db.GetGarminCredentialsValid(userID); err != nil || !valid {
				t.Fatalf("valid = %v, err = %v, want still valid", valid, err)
			}
		}},
		{"SaveGarminCredentials", func(t *testing.T, db *DB, userID int64) {
			if err := db.SaveGarminCredentials(userID, "e@g.com", "new"); err != nil {
				t.Fatalf("SaveGarminCredentials: %v", err)
			}
		}},
		{"SaveGarminCredentialsPendingMFA", func(t *testing.T, db *DB, userID int64) {
			if err := db.SaveGarminCredentialsPendingMFA(userID, "e@g.com", "new", "MFA verification pending"); err != nil {
				t.Fatalf("SaveGarminCredentialsPendingMFA: %v", err)
			}
			// The MFA handler revalidates once the code is accepted.
			if err := db.RevalidateGarminCredentials(userID); err != nil {
				t.Fatalf("RevalidateGarminCredentials: %v", err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestDB(t)
			u, _ := db.CreateUser("rejected_reset@example.com")
			_ = db.SaveGarminCredentials(u.ID, "e@g.com", "p")
			t0 := time.Date(2026, 3, 1, 2, 0, 0, 0, time.UTC)
			recordRejected(t, db, u.ID, t0)
			if got := recordRejected(t, db, u.ID, t0.Add(24*time.Hour)); got != 2 {
				t.Fatalf("count before reset = %d, want 2", got)
			}

			tc.reset(t, db, u.ID)

			if got := recordRejected(t, db, u.ID, t0.Add(48*time.Hour)); got != 1 {
				t.Errorf("count after reset = %d, want 1", got)
			}
		})
	}
}

func TestRecordGarminLoginRejected_IgnoresInvalidOrMissing(t *testing.T) {
	db := openTestDB(t)
	invalid, _ := db.CreateUser("rejected_invalid@example.com")
	_ = db.SaveGarminCredentials(invalid.ID, "e@g.com", "p")
	_ = db.InvalidateGarminCredentials(invalid.ID, "bad password")
	missing, _ := db.CreateUser("rejected_missing@example.com")
	t0 := time.Date(2026, 3, 1, 2, 0, 0, 0, time.UTC)

	for name, id := range map[string]int64{"invalid": invalid.ID, "missing": missing.ID} {
		if got := recordRejected(t, db, id, t0); got != 0 {
			t.Errorf("%s credentials: count = %d, want 0", name, got)
		}
	}
}

func TestGarminReconnectEmailDue(t *testing.T) {
	setup := func(t *testing.T) (*DB, int64) {
		t.Helper()
		db := openTestDB(t)
		u, err := db.CreateUser("reconnect_email@example.com")
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		if err := db.SaveGarminCredentials(u.ID, "e@g.com", "p"); err != nil {
			t.Fatalf("SaveGarminCredentials: %v", err)
		}
		return db, u.ID
	}
	invalidate := func(t *testing.T, db *DB, userID int64) {
		t.Helper()
		if err := db.InvalidateGarminCredentials(userID, "rejected"); err != nil {
			t.Fatalf("InvalidateGarminCredentials: %v", err)
		}
	}
	mark := func(t *testing.T, db *DB, userID int64) {
		t.Helper()
		if err := db.MarkGarminReconnectEmailDue(userID); err != nil {
			t.Fatalf("MarkGarminReconnectEmailDue: %v", err)
		}
	}
	wantDue := func(t *testing.T, db *DB, when string, want ...int64) {
		t.Helper()
		users, err := db.UsersDueGarminReconnectEmail()
		if err != nil {
			t.Fatalf("UsersDueGarminReconnectEmail: %v", err)
		}
		var got []int64
		for _, u := range users {
			got = append(got, u.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: due users = %v, want %v", when, got, want)
		}
	}

	t.Run("valid connection is not marked", func(t *testing.T) {
		db, id := setup(t)
		mark(t, db, id)
		wantDue(t, db, "after marking")
		// The list hides valid connections, so only invalidating shows
		// whether the flag was stored.
		invalidate(t, db, id)
		wantDue(t, db, "after a later invalidation")
	})

	t.Run("invalid connection is due until cleared", func(t *testing.T) {
		db, id := setup(t)
		invalidate(t, db, id)
		wantDue(t, db, "before marking")
		mark(t, db, id)
		wantDue(t, db, "after marking", id)
		if err := db.ClearGarminReconnectEmailDue(id); err != nil {
			t.Fatalf("ClearGarminReconnectEmailDue: %v", err)
		}
		wantDue(t, db, "after clearing")
	})

	for name, reconnect := range map[string]func(*DB, int64) error{
		"RevalidateGarminCredentials": func(db *DB, id int64) error {
			return db.RevalidateGarminCredentials(id)
		},
		"SaveGarminCredentials": func(db *DB, id int64) error {
			return db.SaveGarminCredentials(id, "e@g.com", "new")
		},
		"SaveGarminCredentialsPendingMFA": func(db *DB, id int64) error {
			return db.SaveGarminCredentialsPendingMFA(id, "e@g.com", "new", "MFA verification pending")
		},
	} {
		t.Run(name+" withdraws the email", func(t *testing.T) {
			db, id := setup(t)
			invalidate(t, db, id)
			mark(t, db, id)
			wantDue(t, db, "after marking", id)
			if err := reconnect(db, id); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			wantDue(t, db, "after reconnecting")
			// A leftover flag would only surface at the next invalidation.
			invalidate(t, db, id)
			wantDue(t, db, "after a later invalidation")
		})
	}

	for name, update := range map[string]string{
		"user with sync disabled": `UPDATE users SET sync_enabled = 0 WHERE id = ?`,
		"inactive user":           `UPDATE users SET is_active = 0 WHERE id = ?`,
	} {
		t.Run(name+" is not listed", func(t *testing.T) {
			db, id := setup(t)
			invalidate(t, db, id)
			mark(t, db, id)
			wantDue(t, db, "before the change", id)
			if _, err := db.db.Exec(update, id); err != nil {
				t.Fatalf("update user: %v", err)
			}
			wantDue(t, db, "after the change")
		})
	}
}

func TestEFBCredentials_Revalidate(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("efb_rev@example.com")
	_ = db.SaveGarminCredentials(u.ID, "e@g.com", "p")
	_ = db.SaveEFBCredentials(u.ID, "u", "p")
	_ = db.InvalidateEFBCredentials(u.ID, "transient")

	if err := db.RevalidateEFBCredentials(u.ID); err != nil {
		t.Fatalf("RevalidateEFBCredentials: %v", err)
	}

	valid, err := db.GetEFBCredentialsValid(u.ID)
	if err != nil || !valid {
		t.Fatalf("expected valid=true after revalidate, got valid=%v err=%v", valid, err)
	}

	users, _ := db.GetSyncableUsers()
	found := false
	for _, su := range users {
		if su.ID == u.ID {
			found = true
		}
	}
	if !found {
		t.Error("revalidated efb user should reappear in syncable users")
	}
}

// Revalidate must not touch updated_at when is_valid is already 1, so the
// engine can call it on every successful run without spurious writes.
func TestRevalidate_NoOpWhenAlreadyValid(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("revalid_noop@example.com")
	_ = db.SaveGarminCredentials(u.ID, "e@g.com", "p")
	_ = db.SaveEFBCredentials(u.ID, "u", "p")

	var garminBefore, efbBefore string
	if err := db.db.QueryRow(`SELECT updated_at FROM garmin_credentials WHERE user_id = ?`, u.ID).Scan(&garminBefore); err != nil {
		t.Fatalf("read garmin updated_at: %v", err)
	}
	if err := db.db.QueryRow(`SELECT updated_at FROM efb_credentials WHERE user_id = ?`, u.ID).Scan(&efbBefore); err != nil {
		t.Fatalf("read efb updated_at: %v", err)
	}

	// Sleep enough that any SQLite datetime('now') tick would change.
	time.Sleep(1100 * time.Millisecond)

	if err := db.RevalidateGarminCredentials(u.ID); err != nil {
		t.Fatalf("RevalidateGarminCredentials: %v", err)
	}
	if err := db.RevalidateEFBCredentials(u.ID); err != nil {
		t.Fatalf("RevalidateEFBCredentials: %v", err)
	}

	var garminAfter, efbAfter string
	_ = db.db.QueryRow(`SELECT updated_at FROM garmin_credentials WHERE user_id = ?`, u.ID).Scan(&garminAfter)
	_ = db.db.QueryRow(`SELECT updated_at FROM efb_credentials WHERE user_id = ?`, u.ID).Scan(&efbAfter)

	if garminAfter != garminBefore {
		t.Errorf("garmin updated_at changed on no-op revalidate: %q -> %q", garminBefore, garminAfter)
	}
	if efbAfter != efbBefore {
		t.Errorf("efb updated_at changed on no-op revalidate: %q -> %q", efbBefore, efbAfter)
	}
}

func TestGetCredentialsValid_NoRow(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("no_creds@example.com")

	gv, err := db.GetGarminCredentialsValid(u.ID)
	if err != nil || gv {
		t.Errorf("garmin: expected (false, nil) for missing row, got (%v, %v)", gv, err)
	}
	ev, err := db.GetEFBCredentialsValid(u.ID)
	if err != nil || ev {
		t.Errorf("efb: expected (false, nil) for missing row, got (%v, %v)", ev, err)
	}
}

func TestEFBSession_RoundTrip(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("session@example.com")
	_ = db.SaveEFBCredentials(u.ID, "u", "p")

	cookie := []byte("session-cookie-value")
	expiresAt := time.Now().Add(24 * time.Hour).Truncate(time.Second)

	if err := db.SaveEFBSession(u.ID, cookie, expiresAt); err != nil {
		t.Fatalf("SaveEFBSession: %v", err)
	}

	gotCookie, gotExpiry, err := db.GetEFBSession(u.ID)
	if err != nil {
		t.Fatalf("GetEFBSession: %v", err)
	}
	if string(gotCookie) != string(cookie) {
		t.Errorf("cookie = %q, want %q", gotCookie, cookie)
	}
	// Allow 1-second tolerance for time round-trip through SQLite text format.
	if diff := gotExpiry.Sub(expiresAt); diff < -time.Second || diff > time.Second {
		t.Errorf("expiresAt diff = %v", diff)
	}
}

// ──────────────────────────────────────────────
// Activity tests
// ──────────────────────────────────────────────

func TestRecordActivity_InsertAndQuery(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("act@example.com")

	err := db.RecordActivity(u.ID, "act-1", "Morning Run", "running", "2024-01-01", "success", "")
	if err != nil {
		t.Fatalf("RecordActivity: %v", err)
	}

	synced, err := db.IsActivitySynced(u.ID, "act-1")
	if err != nil {
		t.Fatalf("IsActivitySynced: %v", err)
	}
	if !synced {
		t.Error("expected activity to be synced")
	}
}

func TestRecordActivity_Upsert(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("act_ups@example.com")

	_ = db.RecordActivity(u.ID, "act-1", "Old Name", "running", "2024-01-01", "failed", "err")
	_ = db.RecordActivity(u.ID, "act-1", "New Name", "running", "2024-01-01", "success", "")

	synced, _ := db.IsActivitySynced(u.ID, "act-1")
	if !synced {
		t.Error("expected success after upsert")
	}
}

func TestIsActivitySynced_False(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("act_ns@example.com")

	synced, err := db.IsActivitySynced(u.ID, "nonexistent")
	if err != nil {
		t.Fatalf("IsActivitySynced: %v", err)
	}
	if synced {
		t.Error("expected false for nonexistent activity")
	}
}

func TestGetFailedActivities(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("failed@example.com")

	_ = db.RecordActivity(u.ID, "act-1", "A", "run", "2024-01-01", "failed", "oops")
	_ = db.RecordActivity(u.ID, "act-2", "B", "run", "2024-01-02", "success", "")
	_ = db.RecordActivity(u.ID, "act-3", "C", "run", "2024-01-03", "failed", "nope")

	failed, err := db.GetFailedActivities(u.ID)
	if err != nil {
		t.Fatalf("GetFailedActivities: %v", err)
	}
	if len(failed) != 2 {
		t.Fatalf("expected 2 failed activities, got %d", len(failed))
	}
}

// A failed activity's trip metadata must survive to the retry, including when
// a later write (a retry of the row, recorded without metadata) upserts it.
func TestGetFailedActivities_TripMetaRoundTripAndPreserved(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("tripmeta@example.com")

	meta := ActivityTripMeta{
		StartTime:    time.Date(2026, 3, 2, 9, 15, 30, 0, time.UTC),
		DurationSecs: 5400,
		StartLat:     47.58,
		StartLng:     12.70,
		EndLat:       47.60,
		EndLng:       12.71,
	}
	if err := db.RecordActivityWithMeta(u.ID, "act-1", "A", "kayaking", "2026-03-02", "failed", "download", meta); err != nil {
		t.Fatalf("RecordActivityWithMeta: %v", err)
	}
	if err := db.RecordActivity(u.ID, "act-1", "A", "kayaking", "2026-03-02", "failed", "again"); err != nil {
		t.Fatalf("RecordActivity: %v", err)
	}
	if err := db.RecordActivityWithResponse(u.ID, "act-1", "A", "kayaking", "2026-03-02", "failed", "rejected", 200, 10, "", ActivityTripMeta{}); err != nil {
		t.Fatalf("RecordActivityWithResponse: %v", err)
	}

	failed, err := db.GetFailedActivities(u.ID)
	if err != nil {
		t.Fatalf("GetFailedActivities: %v", err)
	}
	if len(failed) != 1 {
		t.Fatalf("expected 1 failed activity, got %d", len(failed))
	}
	if got := failed[0].TripMeta; got != meta {
		t.Errorf("TripMeta = %+v, want %+v", got, meta)
	}
}

// Rows recorded without metadata (as all rows before migration 0016 were)
// come back with a zero TripMeta.
func TestGetFailedActivities_NoTripMeta(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("notripmeta@example.com")

	_ = db.RecordActivity(u.ID, "act-1", "A", "kayaking", "2026-03-02", "failed", "oops")

	failed, err := db.GetFailedActivities(u.ID)
	if err != nil {
		t.Fatalf("GetFailedActivities: %v", err)
	}
	if len(failed) != 1 {
		t.Fatalf("expected 1 failed activity, got %d", len(failed))
	}
	if got := failed[0].TripMeta; got != (ActivityTripMeta{}) {
		t.Errorf("TripMeta = %+v, want zero", got)
	}
}

func TestIncrementRetryCount(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("retry@example.com")

	_ = db.RecordActivity(u.ID, "act-1", "A", "run", "2024-01-01", "failed", "err")
	_ = db.IncrementRetryCount(u.ID, "act-1")
	_ = db.IncrementRetryCount(u.ID, "act-1")
	_ = db.IncrementRetryCount(u.ID, "act-1") // retry_count = 3 → filtered out

	failed, _ := db.GetFailedActivities(u.ID)
	if len(failed) != 0 {
		t.Errorf("expected 0 results after retry_count>=3, got %d", len(failed))
	}
}

func TestMarkPermanentFailure(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("permfail@example.com")

	_ = db.RecordActivity(u.ID, "act-1", "A", "run", "2024-01-01", "failed", "err")
	if err := db.MarkPermanentFailure(u.ID, "act-1"); err != nil {
		t.Fatalf("MarkPermanentFailure: %v", err)
	}

	failed, _ := db.GetFailedActivities(u.ID)
	if len(failed) != 0 {
		t.Error("permanent failure should not appear in failed list")
	}
}

// ──────────────────────────────────────────────
// Sync run tests
// ──────────────────────────────────────────────

func TestCreateAndGetSyncRun(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("syncrun@example.com")

	id, err := db.CreateSyncRun(u.ID, "scheduled")
	if err != nil {
		t.Fatalf("CreateSyncRun: %v", err)
	}

	run, err := db.GetSyncRun(id)
	if err != nil {
		t.Fatalf("GetSyncRun: %v", err)
	}
	if run == nil {
		t.Fatal("expected run, got nil")
	}
	if run.Status != "running" {
		t.Errorf("status = %q, want running", run.Status)
	}
	if run.Trigger != "scheduled" {
		t.Errorf("trigger = %q, want scheduled", run.Trigger)
	}
}

func TestUpdateSyncRun(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("syncupdate@example.com")

	id, _ := db.CreateSyncRun(u.ID, "manual")
	err := db.UpdateSyncRun(id, "completed", 10, 8, 1, 1, 3, "")
	if err != nil {
		t.Fatalf("UpdateSyncRun: %v", err)
	}

	run, _ := db.GetSyncRun(id)
	if run.Status != "completed" {
		t.Errorf("status = %q, want completed", run.Status)
	}
	if run.ActivitiesFound != 10 {
		t.Errorf("found = %d, want 10", run.ActivitiesFound)
	}
	if run.TripsCreated != 3 {
		t.Errorf("trips_created = %d, want 3", run.TripsCreated)
	}
	if run.FinishedAt == nil {
		t.Error("finished_at should be set")
	}
}

func TestGetSyncHistory(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("synchistory@example.com")

	for i := 0; i < 5; i++ {
		db.CreateSyncRun(u.ID, "scheduled")
	}

	history, err := db.GetSyncHistory(u.ID, 3)
	if err != nil {
		t.Fatalf("GetSyncHistory: %v", err)
	}
	if len(history) != 3 {
		t.Errorf("expected 3 runs, got %d", len(history))
	}
}

func TestGetSyncRun_NotFound(t *testing.T) {
	db := openTestDB(t)

	run, err := db.GetSyncRun(9999)
	if err != nil {
		t.Fatalf("GetSyncRun: %v", err)
	}
	if run != nil {
		t.Error("expected nil for non-existent run")
	}
}

// ──────────────────────────────────────────────
// Session / magic link tests
// ──────────────────────────────────────────────

func TestMagicLink_ValidateSuccess(t *testing.T) {
	db := openTestDB(t)

	email := "magic@example.com"
	tokenHash := "abc123hash"
	expiresAt := time.Now().Add(15 * time.Minute)

	if err := db.CreateMagicLink(email, tokenHash, expiresAt); err != nil {
		t.Fatalf("CreateMagicLink: %v", err)
	}

	got, err := db.ValidateMagicLink(tokenHash)
	if err != nil {
		t.Fatalf("ValidateMagicLink: %v", err)
	}
	if got != email {
		t.Errorf("email = %q, want %q", got, email)
	}
}

// ValidateMagicLink enforces expiry with a SQL string comparison against
// datetime('now'), which is only correct while expires_at is stored in that
// exact layout. An RFC3339 value would sort above every datetime('now') and
// the link would never expire, so pin the stored format.
func TestMagicLink_StoredExpiryFormat(t *testing.T) {
	db := openTestDB(t)

	// One clock read for both the expectation and the value written, so a
	// second boundary landing between them cannot fail the test spuriously.
	now := time.Now()
	want := now.Add(time.Hour).UTC().Format("2006-01-02 15:04:05")
	if err := db.CreateMagicLink("fmt@e.com", "fmthash", now.Add(time.Hour)); err != nil {
		t.Fatalf("CreateMagicLink: %v", err)
	}

	var got string
	if err := db.db.QueryRow(
		`SELECT expires_at FROM magic_links WHERE token_hash = ?`, "fmthash",
	).Scan(&got); err != nil {
		t.Fatalf("select expires_at: %v", err)
	}
	if got != want {
		t.Errorf("expires_at = %q, want %q", got, want)
	}

	// Behavioural half. Asserting that a *future* value sorts above
	// datetime('now') would prove nothing — an RFC3339 value does too. The
	// inversion is same-day: 'T' (0x54) sorts above ' ' (0x20), so an RFC3339
	// timestamp from earlier today still compares as later and the link would
	// never expire. So assert on an already-expired row instead.
	if err := db.CreateMagicLink("fmt2@e.com", "fmthash2", now.Add(-time.Minute)); err != nil {
		t.Fatalf("CreateMagicLink (past): %v", err)
	}
	var stillUnexpired bool
	if err := db.db.QueryRow(
		`SELECT expires_at > datetime('now') FROM magic_links WHERE token_hash = ?`, "fmthash2",
	).Scan(&stillUnexpired); err != nil {
		t.Fatalf("compare: %v", err)
	}
	if stillUnexpired {
		t.Error("an already-expired link compares as unexpired; expiry is not enforced")
	}
}

func TestMagicLink_UsedTwice(t *testing.T) {
	db := openTestDB(t)

	_ = db.CreateMagicLink("m@e.com", "hash1", time.Now().Add(time.Hour))
	_, _ = db.ValidateMagicLink("hash1")

	_, err := db.ValidateMagicLink("hash1")
	if !errors.Is(err, ErrMagicLinkUsed) {
		t.Errorf("err = %v, want ErrMagicLinkUsed", err)
	}
}

func TestMagicLink_Expired(t *testing.T) {
	db := openTestDB(t)

	_ = db.CreateMagicLink("m@e.com", "expiredhash", time.Now().Add(-time.Minute))

	_, err := db.ValidateMagicLink("expiredhash")
	if !errors.Is(err, ErrMagicLinkExpired) {
		t.Errorf("err = %v, want ErrMagicLinkExpired", err)
	}
}

func TestMagicLink_NotFound(t *testing.T) {
	db := openTestDB(t)

	_, err := db.ValidateMagicLink("notexist")
	if !errors.Is(err, ErrMagicLinkNotFound) {
		t.Errorf("err = %v, want ErrMagicLinkNotFound", err)
	}
}

// Consumption is a single conditional UPDATE, so a double-submitted
// confirmation form cannot mint two sessions from one link.
func TestMagicLink_ConcurrentConsume(t *testing.T) {
	db := openTestDB(t)

	_ = db.CreateMagicLink("race@e.com", "racehash", time.Now().Add(time.Hour))

	const n = 8
	var wg sync.WaitGroup
	results := make([]error, n)
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, results[i] = db.ValidateMagicLink("racehash")
		}(i)
	}
	close(start)
	wg.Wait()

	var ok int
	for i, err := range results {
		if err == nil {
			ok++
		} else if !errors.Is(err, ErrMagicLinkUsed) {
			t.Errorf("goroutine %d: err = %v, want nil or ErrMagicLinkUsed", i, err)
		}
	}
	if ok != 1 {
		t.Errorf("%d goroutines consumed the link, want exactly 1", ok)
	}
}

func TestSession_CreateAndGet(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("sess@example.com")

	tokenHash := "session-token-hash"
	expiresAt := time.Now().Add(24 * time.Hour)

	if err := db.CreateSession(u.ID, tokenHash, expiresAt); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	uid, err := db.GetSession(tokenHash)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if uid != u.ID {
		t.Errorf("userID = %d, want %d", uid, u.ID)
	}
}

func TestSession_Expired(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("sess_exp@example.com")

	_ = db.CreateSession(u.ID, "expsess", time.Now().Add(-time.Second))

	_, err := db.GetSession("expsess")
	if err == nil {
		t.Error("expected error for expired session, got nil")
	}
}

func TestSession_NotFound(t *testing.T) {
	db := openTestDB(t)

	_, err := db.GetSession("ghost-token")
	if err == nil {
		t.Error("expected error for missing session, got nil")
	}
}

func TestSession_Delete(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("sess_del@example.com")

	_ = db.CreateSession(u.ID, "deltok", time.Now().Add(time.Hour))
	if err := db.DeleteSession("deltok"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	_, err := db.GetSession("deltok")
	if err == nil {
		t.Error("expected error after delete, got nil")
	}
}

func TestCleanupExpired(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("cleanup@example.com")

	// Magic links straddling the retention boundary. The two "just inside"
	// cases are the interesting ones: they must SURVIVE, so a late clicker
	// still gets "expired" rather than "invalid link". See magicLinkRetention.
	//
	// The boundary pair sits 1h either side of the 7-day grace, which pins the
	// constant: any retention shorter than ~7d deletes just-inside-ml, any
	// longer keeps just-outside-ml. Fixtures a day apart would leave the window
	// free to drift by days without failing anything.
	grace := 7 * 24 * time.Hour
	_ = db.CreateMagicLink("cleanup@example.com", "fresh-ml", time.Now().Add(time.Hour))
	_ = db.CreateMagicLink("cleanup@example.com", "recent-ml", time.Now().Add(-time.Minute))
	_ = db.CreateMagicLink("cleanup@example.com", "just-inside-ml", time.Now().Add(-grace+time.Hour))
	_ = db.CreateMagicLink("cleanup@example.com", "just-outside-ml", time.Now().Add(-grace-time.Hour))
	_ = db.CreateMagicLink("cleanup@example.com", "ancient-ml", time.Now().Add(-30*24*time.Hour))

	// Sessions have no grace period — expired means deletable.
	_ = db.CreateSession(u.ID, "expired-sess", time.Now().Add(-time.Minute))
	_ = db.CreateSession(u.ID, "valid-sess", time.Now().Add(time.Hour))

	stats, err := db.CleanupExpired()
	if err != nil {
		t.Fatalf("CleanupExpired: %v", err)
	}
	// Deliberately unequal counts: with both expectations at 1, swapping the
	// two assignments in CleanupExpired would go undetected, and that log line
	// is the only observability this sweep has.
	if stats.MagicLinks != 2 {
		t.Errorf("stats.MagicLinks = %d, want 2", stats.MagicLinks)
	}
	if stats.Sessions != 1 {
		t.Errorf("stats.Sessions = %d, want 1", stats.Sessions)
	}

	// Assert on row presence, not on ValidateMagicLink returning an error: a
	// retained-but-expired row also errors, so an error-based assertion would
	// pass whether or not the row was deleted.
	for _, tc := range []struct {
		token string
		want  bool
	}{
		{"fresh-ml", true},
		{"recent-ml", true},        // expired 1m ago — well inside the grace
		{"just-inside-ml", true},   // expired 6d23h ago — 1h inside
		{"just-outside-ml", false}, // expired 7d1h ago — 1h outside
		{"ancient-ml", false},      // expired 30d ago
	} {
		if got := magicLinkExists(t, db, tc.token); got != tc.want {
			t.Errorf("magic link %q exists = %v, want %v", tc.token, got, tc.want)
		}
	}

	for _, tc := range []struct {
		token string
		want  bool
	}{
		{"valid-sess", true},
		{"expired-sess", false},
	} {
		if got := sessionExists(t, db, tc.token); got != tc.want {
			t.Errorf("session %q exists = %v, want %v", tc.token, got, tc.want)
		}
	}

	// The surviving fresh link is still usable.
	email, err := db.ValidateMagicLink("fresh-ml")
	if err != nil {
		t.Errorf("fresh magic link should survive cleanup: %v", err)
	}
	if email != "cleanup@example.com" {
		t.Errorf("magic link email = %q", email)
	}
}

// TestCleanupExpired_KeepsExpiredLinkClassifiable is the regression test for
// the interaction between the sweep and magic-link error messages: deleting a
// link the moment it expires would collapse ErrMagicLinkExpired into
// ErrMagicLinkNotFound, turning "this login link has expired" back into the
// vaguer "invalid or missing login link".
func TestCleanupExpired_KeepsExpiredLinkClassifiable(t *testing.T) {
	db := openTestDB(t)
	_ = db.CreateMagicLink("late@example.com", "late-ml", time.Now().Add(-time.Minute))

	if _, err := db.CleanupExpired(); err != nil {
		t.Fatalf("CleanupExpired: %v", err)
	}

	_, err := db.ValidateMagicLink("late-ml")
	if !errors.Is(err, ErrMagicLinkExpired) {
		t.Errorf("err = %v, want ErrMagicLinkExpired (got ErrMagicLinkNotFound? the sweep deleted the row too eagerly)", err)
	}
}

func magicLinkExists(t *testing.T, db *DB, tokenHash string) bool {
	t.Helper()
	return rowExists(t, db, `SELECT COUNT(*) FROM magic_links WHERE token_hash = ?`, tokenHash)
}

func sessionExists(t *testing.T, db *DB, tokenHash string) bool {
	t.Helper()
	return rowExists(t, db, `SELECT COUNT(*) FROM sessions WHERE token_hash = ?`, tokenHash)
}

func rowExists(t *testing.T, db *DB, query, tokenHash string) bool {
	t.Helper()
	var n int
	if err := db.db.QueryRow(query, tokenHash).Scan(&n); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return n > 0
}

// ──────────────────────────────────────────────
// Cascade delete test
// ──────────────────────────────────────────────

func TestDeleteUser_Cascade(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("cascade@example.com")

	_ = db.SaveGarminCredentials(u.ID, "g@g.com", "p")
	_ = db.SaveEFBCredentials(u.ID, "efbu", "efbp")
	_ = db.RecordActivity(u.ID, "act-1", "A", "run", "2024-01-01", "success", "")
	runID, _ := db.CreateSyncRun(u.ID, "scheduled")
	_ = db.CreateSession(u.ID, "cascade-tok", time.Now().Add(time.Hour))

	if err := db.DeleteUser(u.ID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}

	// Verify all child rows are gone.
	tables := []struct {
		table  string
		column string
	}{
		{"garmin_credentials", "user_id"},
		{"efb_credentials", "user_id"},
		{"synced_activities", "user_id"},
		{"sync_runs", "user_id"},
		{"sessions", "user_id"},
	}

	for _, tc := range tables {
		var count int
		db.db.QueryRow(
			`SELECT COUNT(*) FROM `+tc.table+` WHERE `+tc.column+` = ?`, u.ID,
		).Scan(&count)
		if count != 0 {
			t.Errorf("expected 0 rows in %s after user delete, got %d", tc.table, count)
		}
	}

	_ = runID // used above
}

// ──────────────────────────────────────────────
// Response diagnostics (migration 0008) tests
// ──────────────────────────────────────────────

func TestRecordActivityWithResponse_StoresDiagnostics(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("diag@example.com")

	body := "<html><body>silent reject content</body></html>"
	err := db.RecordActivityWithResponse(
		u.ID, "act-diag", "A", "kayaking", "2026-04-28",
		"failed", "efb: upload did not succeed: ...",
		200, len(body), body, ActivityTripMeta{},
	)
	if err != nil {
		t.Fatalf("RecordActivityWithResponse: %v", err)
	}

	got, err := db.GetFailedActivities(u.ID)
	if err != nil {
		t.Fatalf("GetFailedActivities: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 failed activity, got %d", len(got))
	}
	a := got[0]
	if a.ResponseStatusCode != 200 {
		t.Errorf("ResponseStatusCode = %d, want 200", a.ResponseStatusCode)
	}
	if a.ResponseSizeBytes != len(body) {
		t.Errorf("ResponseSizeBytes = %d, want %d", a.ResponseSizeBytes, len(body))
	}
	if a.ResponseBodyExcerpt != body {
		t.Errorf("ResponseBodyExcerpt = %q, want %q", a.ResponseBodyExcerpt, body)
	}
}

func TestRecordActivityWithResponse_RotationCap(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("rotation@example.com")

	// Insert 7 silent rejections in order, each with a unique body excerpt.
	// synced_at uses datetime('now') with second-level precision in SQLite,
	// so explicitly bump after each insert to make ordering deterministic.
	for i := 1; i <= 7; i++ {
		body := "body-" + itoa(i)
		err := db.RecordActivityWithResponse(
			u.ID, "act-"+itoa(i), "A", "kayaking", "2026-04-28",
			"failed", "rejection", 200, len(body), body, ActivityTripMeta{},
		)
		if err != nil {
			t.Fatalf("RecordActivityWithResponse #%d: %v", i, err)
		}
		// Force monotonically increasing synced_at so the most-recent N
		// keep the most-recent inserts even within the same second.
		if _, err := db.db.Exec(
			`UPDATE synced_activities
			    SET synced_at = datetime('now', '+'||?||' seconds')
			  WHERE garmin_activity_id = ?`,
			i, "act-"+itoa(i),
		); err != nil {
			t.Fatalf("bump synced_at: %v", err)
		}
	}

	// Trigger one more rotation pass so the cap is enforced after the
	// final synced_at update above (the prune runs inside
	// RecordActivityWithResponse, which uses the synced_at value at insert
	// time — so we replay one of the rows to re-prune with the bumped
	// timestamps).
	body := "body-final"
	if err := db.RecordActivityWithResponse(
		u.ID, "act-7", "A", "kayaking", "2026-04-28",
		"failed", "rejection", 200, len(body), body, ActivityTripMeta{},
	); err != nil {
		t.Fatalf("RecordActivityWithResponse rotation pass: %v", err)
	}

	var nonNullCount int
	if err := db.db.QueryRow(
		`SELECT COUNT(*) FROM synced_activities WHERE response_body_excerpt IS NOT NULL`,
	).Scan(&nonNullCount); err != nil {
		t.Fatalf("count: %v", err)
	}
	if nonNullCount != MaxStoredResponseBodies {
		t.Errorf("non-null body excerpts = %d, want %d", nonNullCount, MaxStoredResponseBodies)
	}

	// Status code and size must remain on every failed row, only the body
	// is rotated out. Expect 7 rows total with non-NULL status code.
	var withStatus int
	if err := db.db.QueryRow(
		`SELECT COUNT(*) FROM synced_activities WHERE response_status_code IS NOT NULL`,
	).Scan(&withStatus); err != nil {
		t.Fatalf("count status: %v", err)
	}
	if withStatus != 7 {
		t.Errorf("non-null status codes = %d, want 7", withStatus)
	}
}

// TestRecordActivityWithResponse_RotationCap_SameSecond locks in the
// id-based tiebreak when many inserts collide on the same second-precision
// synced_at value. SQLite serialises writes (MaxOpenConns=1) and id
// auto-increments, so the prune query's secondary sort by id DESC must
// keep the highest-id rows.
func TestRecordActivityWithResponse_RotationCap_SameSecond(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("same-second@example.com")

	// Record 7 silent rejections back-to-back. datetime('now') likely
	// returns the same value for all of them, so the id DESC tiebreak
	// is what determines which 5 keep their excerpts.
	var ids []int64
	for i := 1; i <= 7; i++ {
		body := "body-" + itoa(i)
		if err := db.RecordActivityWithResponse(
			u.ID, "act-"+itoa(i), "A", "k", "2026-04-28",
			"failed", "rejection", 200, len(body), body, ActivityTripMeta{},
		); err != nil {
			t.Fatalf("RecordActivityWithResponse #%d: %v", i, err)
		}
		var id int64
		_ = db.db.QueryRow(
			`SELECT id FROM synced_activities WHERE garmin_activity_id = ?`,
			"act-"+itoa(i),
		).Scan(&id)
		ids = append(ids, id)
	}

	// Top-5 highest ids should retain their excerpts.
	wantKept := map[int64]bool{
		ids[2]: true, // 3
		ids[3]: true, // 4
		ids[4]: true, // 5
		ids[5]: true, // 6
		ids[6]: true, // 7
	}

	rows, err := db.db.Query(
		`SELECT id, response_body_excerpt FROM synced_activities WHERE user_id = ?`,
		u.ID,
	)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var excerpt *string
		if err := rows.Scan(&id, &excerpt); err != nil {
			t.Fatal(err)
		}
		if wantKept[id] {
			if excerpt == nil {
				t.Errorf("id %d: expected excerpt retained, got NULL", id)
			}
		} else {
			if excerpt != nil {
				t.Errorf("id %d: expected excerpt pruned, got %q", id, *excerpt)
			}
		}
	}
}

func TestRecordActivityWithResponse_NoExcerptDoesNotPrune(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("no-prune@example.com")

	// Pre-populate 5 rows with full excerpts.
	for i := 1; i <= MaxStoredResponseBodies; i++ {
		_ = db.RecordActivityWithResponse(
			u.ID, "act-"+itoa(i), "A", "k", "2026-04-28",
			"failed", "rejection", 200, 10, "body", ActivityTripMeta{},
		)
	}
	// Now record a download failure: empty body excerpt should NOT prune
	// the existing 5 stored bodies.
	if err := db.RecordActivityWithResponse(
		u.ID, "act-dl", "B", "k", "2026-04-28",
		"failed", "garmin download failed", 0, 0, "", ActivityTripMeta{},
	); err != nil {
		t.Fatalf("RecordActivityWithResponse download: %v", err)
	}

	var nonNull int
	_ = db.db.QueryRow(
		`SELECT COUNT(*) FROM synced_activities WHERE response_body_excerpt IS NOT NULL`,
	).Scan(&nonNull)
	if nonNull != MaxStoredResponseBodies {
		t.Errorf("after empty-excerpt insert, non-null bodies = %d, want %d", nonNull, MaxStoredResponseBodies)
	}
}

func TestGetRecentFailedActivities_IncludeBody(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("includebody@example.com")
	_ = db.RecordActivityWithResponse(
		u.ID, "act-x", "A", "k", "2026-04-28",
		"failed", "rejection", 200, 10, "the-body-text", ActivityTripMeta{},
	)

	without, _ := db.GetRecentFailedActivities(50, false)
	if len(without) != 1 || without[0].ResponseBodyExcerpt != "" {
		t.Errorf("includeBody=false: expected empty body excerpt, got %q", without[0].ResponseBodyExcerpt)
	}
	if without[0].ResponseStatusCode != 200 {
		t.Errorf("includeBody=false: status code should still load, got %d", without[0].ResponseStatusCode)
	}

	with, _ := db.GetRecentFailedActivities(50, true)
	if len(with) != 1 || with[0].ResponseBodyExcerpt != "the-body-text" {
		t.Errorf("includeBody=true: body excerpt = %q, want %q",
			with[0].ResponseBodyExcerpt, "the-body-text")
	}
}

func TestGetFailedActivity_ByID(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("byid@example.com")
	_ = db.RecordActivityWithResponse(
		u.ID, "act-byid", "A", "k", "2026-04-28",
		"failed", "rejection", 200, 10, "body-byid", ActivityTripMeta{},
	)
	all, _ := db.GetRecentFailedActivities(50, true)
	if len(all) != 1 {
		t.Fatalf("expected 1 row, got %d", len(all))
	}

	fa, err := db.GetFailedActivity(all[0].ID)
	if err != nil {
		t.Fatalf("GetFailedActivity: %v", err)
	}
	if fa == nil {
		t.Fatal("GetFailedActivity returned nil")
	}
	if fa.ResponseBodyExcerpt != "body-byid" {
		t.Errorf("body excerpt = %q, want %q", fa.ResponseBodyExcerpt, "body-byid")
	}
	if fa.Email != "byid@example.com" {
		t.Errorf("email = %q", fa.Email)
	}

	// Non-existent ID returns nil, nil.
	missing, err := db.GetFailedActivity(999_999)
	if err != nil {
		t.Errorf("GetFailedActivity missing returned error: %v", err)
	}
	if missing != nil {
		t.Errorf("expected nil for missing id, got %+v", missing)
	}
}

// ──────────────────────────────────────────────
// EFB consent state (migration 0009) tests
// ──────────────────────────────────────────────

func TestEFBConsent_SetClearGet(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("consent@example.com")
	if err := db.SaveEFBCredentials(u.ID, "efbuser", "efbpass"); err != nil {
		t.Fatalf("SaveEFBCredentials: %v", err)
	}

	// Initial state: not required.
	required, notifiedAt, err := db.GetEFBConsentState(u.ID)
	if err != nil {
		t.Fatalf("GetEFBConsentState: %v", err)
	}
	if required {
		t.Error("initial consent_required should be false")
	}
	if notifiedAt != nil {
		t.Errorf("initial consent_notified_at should be nil, got %v", notifiedAt)
	}

	// Mark.
	if err := db.MarkEFBConsentRequired(u.ID); err != nil {
		t.Fatalf("MarkEFBConsentRequired: %v", err)
	}
	required, _, _ = db.GetEFBConsentState(u.ID)
	if !required {
		t.Error("after Mark: consent_required should be true")
	}

	// Mark again is idempotent.
	if err := db.MarkEFBConsentRequired(u.ID); err != nil {
		t.Errorf("second Mark should be idempotent, got: %v", err)
	}

	// Clear.
	if err := db.ClearEFBConsentRequired(u.ID); err != nil {
		t.Fatalf("ClearEFBConsentRequired: %v", err)
	}
	required, _, _ = db.GetEFBConsentState(u.ID)
	if required {
		t.Error("after Clear: consent_required should be false")
	}

	// Clear when already clear is idempotent.
	if err := db.ClearEFBConsentRequired(u.ID); err != nil {
		t.Errorf("second Clear should be idempotent, got: %v", err)
	}
}

func TestEFBConsent_RecordNotified(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("notified@example.com")
	if err := db.SaveEFBCredentials(u.ID, "efbuser", "efbpass"); err != nil {
		t.Fatalf("SaveEFBCredentials: %v", err)
	}

	now := time.Date(2026, 4, 28, 12, 0, 0, 0, time.UTC)
	if err := db.RecordEFBConsentNotified(u.ID, now); err != nil {
		t.Fatalf("RecordEFBConsentNotified: %v", err)
	}

	_, notifiedAt, err := db.GetEFBConsentState(u.ID)
	if err != nil {
		t.Fatalf("GetEFBConsentState: %v", err)
	}
	if notifiedAt == nil {
		t.Fatal("expected notified_at to be set")
	}
	// Allow second-level precision drift via SQLite text round-trip.
	if !notifiedAt.Equal(now) && notifiedAt.Sub(now).Abs() > time.Second {
		t.Errorf("notified_at = %v, want ≈ %v", *notifiedAt, now)
	}

	// Clear should preserve notified_at (rate limit must outlive resolve).
	_ = db.ClearEFBConsentRequired(u.ID)
	_, notifiedAt2, _ := db.GetEFBConsentState(u.ID)
	if notifiedAt2 == nil {
		t.Error("Clear should not wipe consent_notified_at")
	}
}

func TestEFBConsent_NoCredentialsRow(t *testing.T) {
	db := openTestDB(t)
	u, _ := db.CreateUser("nocreds@example.com")

	// User exists but has no efb_credentials row.
	required, notifiedAt, err := db.GetEFBConsentState(u.ID)
	if err != nil {
		t.Errorf("expected nil error for missing row, got: %v", err)
	}
	if required {
		t.Error("missing row should report required=false")
	}
	if notifiedAt != nil {
		t.Error("missing row should report notifiedAt=nil")
	}
}

// TestCredentialEncryption_WrongKey verifies that re-opening the database
// with a different encryption key surfaces a clean error when reading
// credentials, and that the error does not leak plaintext or key bytes.
func TestCredentialEncryption_WrongKey(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "rotation.db")

	keyA := []byte("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
	keyB := []byte("BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB")

	// 1. Open with key A, save credentials.
	dbA, err := Open(dbPath, keyA)
	if err != nil {
		t.Fatalf("Open keyA: %v", err)
	}
	user, err := dbA.CreateUser("rotate@example.com")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := dbA.SaveGarminCredentials(user.ID, "garmin@example.com", "supersecret"); err != nil {
		t.Fatalf("SaveGarminCredentials: %v", err)
	}
	if err := dbA.SaveEFBCredentials(user.ID, "efbuser", "efbsecret"); err != nil {
		t.Fatalf("SaveEFBCredentials: %v", err)
	}
	dbA.Close()

	// 2. Reopen with key B, attempt to read.
	dbB, err := Open(dbPath, keyB)
	if err != nil {
		t.Fatalf("Open keyB: %v", err)
	}
	t.Cleanup(func() { dbB.Close() })

	_, _, errG := dbB.GetGarminCredentials(user.ID)
	if errG == nil {
		t.Fatal("GetGarminCredentials with wrong key should fail")
	}
	_, _, errE := dbB.GetEFBCredentials(user.ID)
	if errE == nil {
		t.Fatal("GetEFBCredentials with wrong key should fail")
	}

	// 3. Errors must not leak plaintext or key material.
	for _, e := range []error{errG, errE} {
		msg := e.Error()
		if strings.Contains(msg, "supersecret") || strings.Contains(msg, "efbsecret") {
			t.Errorf("error message leaks plaintext: %q", msg)
		}
		if strings.Contains(msg, string(keyA)) || strings.Contains(msg, string(keyB)) {
			t.Errorf("error message leaks key material: %q", msg)
		}
	}

	// 4. Re-opening with the original key should still work.
	dbA2, err := Open(dbPath, keyA)
	if err != nil {
		t.Fatalf("Open keyA again: %v", err)
	}
	t.Cleanup(func() { dbA2.Close() })

	email, password, err := dbA2.GetGarminCredentials(user.ID)
	if err != nil {
		t.Fatalf("GetGarminCredentials with original key: %v", err)
	}
	if email != "garmin@example.com" || password != "supersecret" {
		t.Errorf("round-trip mismatch: got (%q, %q)", email, password)
	}
}

// itoa is a tiny test helper to avoid importing strconv just for tests.
func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	const digits = "0123456789"
	var b [20]byte
	bp := len(b)
	neg := i < 0
	if neg {
		i = -i
	}
	for i > 0 {
		bp--
		b[bp] = digits[i%10]
		i /= 10
	}
	if neg {
		bp--
		b[bp] = '-'
	}
	return string(b[bp:])
}

// Pending-MFA credentials must be stored invalid in one write, and a later
// plain save (MFA completed, or re-entered without MFA) must make them valid.
func TestSaveGarminCredentialsPendingMFA(t *testing.T) {
	db := openTestDB(t)
	u, err := db.CreateUser("mfa@example.com")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// Start from valid credentials so the pending save has to flip them.
	if err := db.SaveGarminCredentials(u.ID, "old@example.com", "old"); err != nil {
		t.Fatalf("SaveGarminCredentials: %v", err)
	}
	if err := db.SaveGarminCredentialsPendingMFA(u.ID, "g@example.com", "pw", "MFA verification pending"); err != nil {
		t.Fatalf("SaveGarminCredentialsPendingMFA: %v", err)
	}

	valid, err := db.GetGarminCredentialsValid(u.ID)
	if err != nil {
		t.Fatalf("GetGarminCredentialsValid: %v", err)
	}
	if valid {
		t.Error("pending-MFA credentials are marked valid")
	}
	email, pass, err := db.GetGarminCredentials(u.ID)
	if err != nil {
		t.Fatalf("GetGarminCredentials: %v", err)
	}
	if email != "g@example.com" || pass != "pw" {
		t.Errorf("stored = %q/%q, want the pending credentials", email, pass)
	}
	if got := garminLastError(t, db, u.ID); !got.Valid || got.String != "MFA verification pending" {
		t.Errorf("last_error = %+v, want the pending reason", got)
	}

	if err := db.SaveGarminCredentials(u.ID, "g@example.com", "pw"); err != nil {
		t.Fatalf("SaveGarminCredentials: %v", err)
	}
	if valid, _ := db.GetGarminCredentialsValid(u.ID); !valid {
		t.Error("plain save after pending-MFA did not mark credentials valid")
	}
	if got := garminLastError(t, db, u.ID); got.Valid {
		t.Errorf("last_error = %q after plain save, want NULL", got.String)
	}
}

func garminLastError(t *testing.T, db *DB, userID int64) sql.NullString {
	t.Helper()
	var lastErr sql.NullString
	if err := db.db.QueryRow(`SELECT last_error FROM garmin_credentials WHERE user_id = ?`, userID).Scan(&lastErr); err != nil {
		t.Fatalf("query last_error: %v", err)
	}
	return lastErr
}
