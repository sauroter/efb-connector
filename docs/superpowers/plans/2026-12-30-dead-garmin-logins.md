# Dead Garmin Logins Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** After three nights in which Garmin rejected a user's cached token and the password fallback was exhausted too, mark the connection as needing a reconnect, so the user is prompted and nightly retries stop.

**Architecture:** `garmin_fetch.py` recognises the signature and prints a marker line; `classifyError` turns the marker into a new sentinel that still counts as `ErrGarminUnavailable`. `SyncUsers` collects the affected users, and at the end of the run counts one night for each, unless so many were affected that Garmin itself is the likelier cause. At three nights it calls the existing `InvalidateGarminCredentials`, which already drives the dashboard banner, the feedback diagnosis and the nightly user selection.

**Tech Stack:** Go 1.27, SQLite, Python 3 with garminconnect 0.3.17.

**Spec:** GitHub issue #86 (`gh issue view 86`)

## Global Constraints

- #85 must be merged first. Until then, a user prompted to reconnect cannot repair a dead token through the settings form.
- Never map this signature to `ErrGarminAuth`: a real Garmin block could then disconnect many users at once.
- A plain 429 or 5xx without a rejected token never counts. It does not reset the count either; only a successful sync or a reconnect does.
- Threshold: 3 nights. Nights are counted, not runs, because `daily-sync.yml` can kick the run up to 10 times in one night.
- Stored reason, verbatim: `Garmin no longer accepts the saved login, please reconnect`. Never say "wrong password"; the cause is inferred.
- The marker must not contain `mfa`, `429` or any other keyword `classifyError` matches.
- Do not change the `GarminProvider` interface (open PR #84 is splitting it).
- Read the Garmin sections of CLAUDE.md before touching `internal/garmin` or `scripts/garmin_fetch.py`.
- Each regression test must be shown to fail with its change reverted.
- No production user IDs or emails in code, tests, commits or the PR.
- The PR body contains `Fixes #86`.

## Decisions

- **Why the script detects it, not Go.** When the last login strategy fails with a 429, garminconnect replaces "All login strategies exhausted" with "Too many login attempts", so the text never reaches stderr as an error. The original survives only on `__cause__`. Checked against 0.3.17 with a stubbed client.
- **All five strategies returning 429 does not count.** garminconnect raises "All login strategies rate limited" for that. No strategy looked at the password, so it says nothing about the login.
- **A missing or unreadable token file does not count.** No token was rejected, and the issue asks for both halves.
- **Mass-failure guard:** skip counting when at least 5 users, and at least 25% of the users attempted, show the signature in one run. The existing backlog of dead logins fails together on the first night, so a tighter guard could block the fix permanently. The guard logs a warning when it trips.
- **Manual syncs never count**, but a successful one resets the count and clears the flag. A wrongly flagged user can therefore recover with "sync now".

## Review Focus

- The nightly run is re-kicked after a server restart: one night must count once (Task 2, Task 3).
- The user reconnects at count 2: the next failure starts again at 1 (Task 2).
- Garmin rejects tokens for everyone at once: nobody is flagged (Task 3).
- The last fallback strategy fails with a 429: still recognised (Task 1).
- A flagged user follows the banner to the Garmin settings page: it must not say "Connected" (Task 4).

## Before Task 1: check the guard against production

Read-only, by the operator. Using `GET /internal/admin/users` and `/internal/admin/users/{id}/sync-history`, count how many syncable users currently fail every night with `strategies exhausted` or `too many login attempts`. If that is 25% or more of syncable users (and at least 5), raise the fraction in Task 3 before deploying. Record only the counts.

---

### Task 1: Recognise the signature

**Files:**
- Modify: `scripts/garmin_fetch.py` (`_install_profile_tolerance`, `_login_tolerating_profile`)
- Modify: `internal/garmin/provider.go` (sentinels), `internal/garmin/python.go` (`classifyError`)
- Test: `scripts/garmin_fetch_test.py`, `internal/garmin/python_test.go`

**Interfaces:**
- Produces: `garmin.ErrGarminLoginRejected`. An error carrying it also satisfies `errors.Is(err, garmin.ErrGarminUnavailable)`.
- Produces: stderr line `LOGIN_REJECTED: cached token refused and fallback sign-in exhausted`

- [ ] **Step 1: Write the failing Python tests**

Add `class LoginRejectedMarkerTest(unittest.TestCase)`. Use a small fake client whose `login()` reproduces the library's order, so the tests run without garminconnect:

```python
class _FakeGarmin:
    """login() mirrors garminconnect: profile fetch, then SSO fallback."""

    def __init__(self, status, login_error, token_loaded=True):
        self.status, self.login_error = status, login_error
        self.token_loaded = token_loaded

    def _load_profile_and_settings(self):
        try:
            raise Exception(f"API Error {self.status}")
        except Exception as inner:
            raise _FakeAuthError("Failed to retrieve social profile") from inner

    def login(self, tokenstore=None):
        if self.token_loaded:
            try:
                self._load_profile_and_settings()
                return
            except _FakeAuthError:
                pass
        # The outer message deliberately loses "strategies exhausted".
        raise Exception("Too many login attempts") from Exception(self.login_error)
```

A helper `_stderr_for(client)` calls `gf._login_tolerating_profile(client, "/tokens", _FakeAuthError)`, captures stderr and swallows the exception. Assertions, with `EXHAUSTED = "All login strategies exhausted: Portal returned 429"`:

```python
def test_rejected_token_and_exhausted_fallback(self):
    self.assertIn(gf.LOGIN_REJECTED_MARKER, _stderr_for(_FakeGarmin(401, EXHAUSTED)).splitlines())

def test_rate_limited_or_server_error_profile_is_not_a_rejection(self):
    for status in (429, 503):
        self.assertNotIn("LOGIN_REJECTED", _stderr_for(_FakeGarmin(status, EXHAUSTED)))

def test_no_cached_token(self):
    self.assertNotIn("LOGIN_REJECTED", _stderr_for(_FakeGarmin(401, EXHAUSTED, token_loaded=False)))

def test_every_strategy_rate_limited(self):
    client = _FakeGarmin(401, "All login strategies rate limited (429).")
    self.assertNotIn("LOGIN_REJECTED", _stderr_for(client))

def test_original_exception_still_propagates(self):
    with self.assertRaisesRegex(Exception, "Too many login attempts"):
        gf._login_tolerating_profile(_FakeGarmin(401, EXHAUSTED), "/tokens", _FakeAuthError)
```

Add one test against the real library, decorated `@unittest.skipUnless(importlib.util.find_spec("garminconnect"), "garminconnect not installed")`, so a version bump that changes this behaviour is noticed. Build `Garmin("a@example.com", "x")` and replace its `.client` with a `MagicMock`: `di_refresh_token = None`, `connectapi.side_effect = GarminConnectConnectionError("API Error 401 x")`, `login.side_effect = GarminConnectConnectionError(EXHAUSTED)`. Patch `time.sleep`, and assert the marker is printed.

- [ ] **Step 2: Run them to verify they fail**

Run: `make test-python`
Expected: errors on the missing `LOGIN_REJECTED_MARKER`

- [ ] **Step 3: Implement in `garmin_fetch.py`**

- `LOGIN_REJECTED_MARKER = "LOGIN_REJECTED: cached token refused and fallback sign-in exhausted"`
- `_install_profile_tolerance` returns a mutable state object with `token_rejected = False`, on every path including the missing-hook one. `tolerant()` sets it to `True` just before re-raising a non-transient profile error.
- `_fallback_exhausted(exc) -> bool` walks `__cause__`/`__context__` with a seen-set, as `_profile_error_status` does, looking for `all login strategies exhausted` case-insensitively.
- `_login_tolerating_profile` prints the marker to stderr when login raises, `token_rejected` is set and `_fallback_exhausted(exc)` is true. It then re-raises the original exception. The existing tolerance for optional profile errors stays as it is.

- [ ] **Step 4: Run the Python tests**

Run: `make test-python`
Expected: OK. The real-library test must run, not skip, so use a `.venv` with `requirements.txt` installed.

- [ ] **Step 5: Write the failing Go test**

`TestClassifyError_LoginRejected`, a table over stderr passed to `classifyError(context.Background(), errors.New("exit status 1"), stderr)`:

| stderr | `ErrGarminLoginRejected` | `ErrGarminUnavailable` |
|---|---|---|
| `portal returned 429\nLOGIN_REJECTED: cached token refused and fallback sign-in exhausted\nError connecting to Garmin: Too many login attempts` | true | true |
| `Error connecting to Garmin: Too many login attempts (429)` | false | true |
| `All login strategies exhausted: 403` | false | true |
| `Traceback: print("LOGIN_REJECTED: x") 429` | false | true |

Every row must also be false for `ErrGarminAuth` and `ErrGarminMFARequired`.

- [ ] **Step 6: Run it to verify it fails**

Run: `go test ./internal/garmin -run TestClassifyError_LoginRejected`
Expected: build failure, `undefined: ErrGarminLoginRejected`

- [ ] **Step 7: Implement in Go**

- `provider.go`: `ErrGarminLoginRejected = errors.New("garmin: saved login no longer accepted")`. Its doc comment says it always accompanies `ErrGarminUnavailable`, and that one occurrence is not proof of bad credentials.
- `classifyError`: check for a trimmed stderr line starting with `LOGIN_REJECTED: ` before the keyword checks, following `parseListDiagnostics`. Return an error wrapping both sentinels with `%w`, followed by stderr.

- [ ] **Step 8: Run the tests, then commit**

Run: `go test ./internal/garmin && make test-python`
Expected: PASS

```bash
git add scripts internal/garmin
git commit -m "Recognise a rejected Garmin token with an exhausted fallback login"
```

---

### Task 2: Count rejected nights per user

**Files:**
- Modify: `internal/database/migrations.go` (append 0017), `internal/database/credentials.go`
- Test: `internal/database/db_test.go`

**Interfaces:**
- Produces: `func (d *DB) RecordGarminLoginRejected(userID int64, at time.Time, minGap time.Duration) (count int, err error)`. It returns the new count, or 0 when nothing was counted.
- Changes: `RevalidateGarminCredentials` and `saveGarminCredentials` also reset the count.

- [ ] **Step 1: Write the failing tests**

With `t0` a fixed UTC time and `gap := 12 * time.Hour`:

- `TestRecordGarminLoginRejected_CountsOncePerGap`: calls at `t0`, `t0+1h`, `t0+24h`, `t0+48h` return `1, 0, 2, 3`.
- `TestRecordGarminLoginRejected_ResetBySuccessOrReconnect`: subtests for `RevalidateGarminCredentials`, `SaveGarminCredentials` and `SaveGarminCredentialsPendingMFA`. Count to 2, call the reset, and assert `GetGarminCredentialsValid` is still true for the revalidate subtest. For the pending-MFA subtest, call `RevalidateGarminCredentials` afterwards, as the MFA handler does. The next call, 24h later, returns `1`.
- `TestRecordGarminLoginRejected_IgnoresInvalidOrMissing`: returns `0, nil` for a user already invalid and for a user without credentials.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/database -run TestRecordGarminLoginRejected`
Expected: build failure, method undefined

- [ ] **Step 3: Implement**

- Migration 0017, with a comment explaining why nights are counted rather than runs:

```sql
ALTER TABLE garmin_credentials ADD COLUMN login_rejected_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE garmin_credentials ADD COLUMN login_rejected_at    TEXT;
```

- `RecordGarminLoginRejected`: a single `UPDATE … RETURNING login_rejected_count`, restricted to `is_valid = 1 AND (login_rejected_at IS NULL OR login_rejected_at <= ?)` with the cutoff `at - minGap`. Store times as UTC `2006-01-02 15:04:05`. Map `sql.ErrNoRows` to `0, nil`.
- `RevalidateGarminCredentials`: also set the count to 0 and the timestamp to NULL, and widen the condition to `(is_valid = 0 OR login_rejected_count > 0)`. The current `is_valid = 0` alone would never reset a user at count 1 or 2. Update its doc comment.
- `saveGarminCredentials`: reset both columns in the `ON CONFLICT` branch.

- [ ] **Step 4: Run the tests, then commit**

Run: `go test ./internal/database`
Expected: PASS

```bash
git add internal/database
git commit -m "Count nights on which Garmin rejected a saved login"
```

---

### Task 3: Flag the connection after three nights

**Files:**
- Modify: `internal/sync/engine.go` (`SyncUsers`)
- Test: `internal/sync/engine_test.go`

**Interfaces:**
- Consumes: `garmin.ErrGarminLoginRejected`, `DB.RecordGarminLoginRejected`, `DB.InvalidateGarminCredentials`
- Produces: `func garminRejectionsWidespread(rejected, attempted int) bool`

- [ ] **Step 1: Write the failing tests**

Use `rejected := fmt.Errorf("%w (%w)", garmin.ErrGarminUnavailable, garmin.ErrGarminLoginRejected)` as `listErr`. A helper runs one night: `GetSyncableUsers`, `SyncUsers(ctx, users, 1, nil)`, then advances the time returned by `engine.nowFunc` by 24h.

- `TestSyncUsers_FlagsGarminAfterThreeRejectedNights`: valid after nights 1 and 2, invalid after night 3. The user is gone from `GetSyncableUsers`, and `GetFeedbackDiagnostics` reports `GarminInvalid` with the exact stored reason.
- `TestSyncUsers_SuccessResetsRejectedNights`: rejected twice, one success, rejected twice: still valid. A third rejection flags it.
- `TestSyncUsers_PlainUnavailableNeverCounts`: five nights of `garmin.ErrGarminUnavailable`: still valid. Rejected, rejected, plain, rejected: flagged, because a plain failure does not reset the count.
- `TestSyncUsers_SameNightRekickCountsOnce`: three `SyncUsers` calls without advancing time: still valid.
- `TestSyncUser_ManualRejectionsNeverCount`: three `SyncUser(…, "manual")` calls 24h apart, then two rejected nights: still valid.
- `TestSyncUsers_WidespreadRejectionFlagsNobody`: 6 users, all rejected for four nights: all still valid.
- `TestGarminRejectionsWidespread`: `(0,0)` false, `(4,4)` false, `(5,20)` true, `(5,21)` false, `(25,100)` true.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/sync -run 'Garmin|Reject|Rekick|PlainUnavailable'`
Expected: build failure, `garminRejectionsWidespread` undefined

- [ ] **Step 3: Implement**

- Constants with doc comments: `garminRejectedNightsLimit = 3`, `garminRejectedMinGap = 12 * time.Hour`, `garminWidespreadMinUsers = 5`, `garminWidespreadPercent = 25`, and `garminReconnectReason` holding the text from Global Constraints.
- `garminRejectionsWidespread` is true when `rejected >= garminWidespreadMinUsers && rejected*100 >= attempted*garminWidespreadPercent`.
- The per-user closure in `SyncUsers` also reports `errors.Is(syncErr, garmin.ErrGarminLoginRejected)`. Carry it on `indexedResult`, not on `UserSyncResult`, which is a public JSON shape.
- The results loop collects the rejected user IDs and the number of results received. After the loop and before the `ctx.Err()` return, call a new method `applyGarminRejections(rejected []int64, attempted int)`:
  - if widespread, log a warning with both numbers and return;
  - otherwise call `RecordGarminLoginRejected(id, s.nowFunc(), garminRejectedMinGap)` for each user, and `InvalidateGarminCredentials(id, garminReconnectReason)` once the count reaches the limit;
  - log each count and each flagging with `user_id`; log database errors and continue with the next user.
- `doSync` stays unchanged. Its success path already calls `RevalidateGarminCredentials`, which now resets the count.

- [ ] **Step 4: Run the tests**

Run: `go test -race ./internal/sync`
Expected: PASS

- [ ] **Step 5: Prove the tests catch a regression**

Temporarily make each change, confirm the named test fails, then restore it:

- remove the `applyGarminRejections` call → `FlagsGarminAfterThreeRejectedNights`
- restore the old `WHERE … AND is_valid = 0` in `RevalidateGarminCredentials` → `SuccessResetsRejectedNights`
- match `ErrGarminUnavailable` instead of `ErrGarminLoginRejected` → `PlainUnavailableNeverCounts`

- [ ] **Step 6: Commit**

```bash
git add internal/sync
git commit -m "Ask for a Garmin reconnect after three rejected nights"
```

---

### Task 4: Stop the Garmin settings page from saying "Connected"

The dashboard banner and the settings overview already react to an invalid connection, and the banner's wording is neutral about the cause. The page the banner links to always shows a green "Connected" badge.

**Files:**
- Modify: `internal/web/handlers_credentials.go` (`handleGarminSettingsForm`), `internal/web/templates/pages/settings_garmin.html`
- Modify: `CLAUDE.md`
- Test: `internal/web/handlers_credentials_test.go`

- [ ] **Step 1: Write the failing test**

`TestGarminSettings_ShowsNeedsReauthWhenInvalid`: after `loginAs`, `/settings/garmin` contains `status-connected`. After `h.db.InvalidateGarminCredentials(uid, "x")`, it contains `status-partial` and not `status-connected`.

- [ ] **Step 2: Run it to verify it fails**

Run: `go test ./internal/web -run TestGarminSettings_ShowsNeedsReauthWhenInvalid`
Expected: FAIL, `status-partial` missing

- [ ] **Step 3: Implement**

Pass `"Invalid"` from `GetGarminCredentialsValid`, logging errors the way `handleDashboard` does. In the template, use the same badge switch as `settings.html`: `status-partial` with `common.needs_reauth`. No new i18n keys.

- [ ] **Step 4: Document it in CLAUDE.md**

Add a short subsection under "Garmin token cache and the profile-fetch trap" covering: the `LOGIN_REJECTED:` marker and why it is emitted from Python; three nights, not runs; what resets the count; the guard and its log line; and that a garminconnect bump must be checked with `make test-python` in a venv that has the library, since CI does not run the Python tests.

- [ ] **Step 5: Verify everything, then commit**

Run: `make test && make lint`
Expected: all pass, 0 lint issues

```bash
git add internal/web CLAUDE.md
git commit -m "Show on the Garmin settings page that a reconnect is needed"
```

## After deploying

- Existing dead logins are flagged after the third nightly run, not the first.
- Check the logs after the first run. If the guard warning appears without a Garmin outage, the backlog is larger than assumed and the fraction needs raising.

## Out of scope

- Emailing flagged users. They see the prompt only when they open the dashboard.
- Typed errors in general (#64). The marker line can be folded into that ticket's structured `ERROR:` line.
