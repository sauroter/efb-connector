# Test the Submitted Garmin Password Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Submitting the Garmin settings form always checks the password the user typed, and only a successful check replaces the existing connection.

**Architecture:** `ValidateWithMFA` hands the subprocess a fresh, empty temp token dir, with or without an encryption key, so garminconnect has no cached token to prefer. A new `promoteTokens` helper copies the new tokens into the real store only after the subprocess reports `ok` (direct path or MFA path). Credentials awaiting an MFA code stay in the in-memory `MFASession` instead of overwriting the database row.

**Tech Stack:** Go, Python 3 (garminconnect 0.3.17), SQLite.

**Spec:** GitHub issue #85 (`gh issue view 85`). There is no separate design doc.

## Global Constraints

- "Add a regression test for the change, and prove it fails when the change is temporarily reverted."
- "Read the Garmin sections of CLAUDE.md before touching `internal/garmin` or `scripts/garmin_fetch.py`."
- "Close this item in the same PR (\"Fixes #N\")": the implementation PR body says `Fixes #85`.
- "A failed attempt must leave the existing tokens untouched."
- "Keep the explicit `_install_profile_tolerance` call on the MFA path." `scripts/garmin_fetch.py` needs no change at all; leave it alone.
- Create token temp dirs only with `makeTokenTempDir()` (it resolves symlinks; garminconnect rejects symlinked paths).
- CI does not install garminconnect, so new tests must not import it.
- `CLAUDE.md` is a symlink to `agends.md`; edit `agends.md`.

## Review Focus

1. The user submits a different account, abandons the MFA page, then clicks "sync now": the old account must keep syncing as the old account. (Task 2)
2. The user mistypes the MFA code while a working connection exists: that connection stays valid. (Tasks 1 and 2)
3. The new tokens cannot be written (full or read-only volume): the form reports a failure, not "connected" on the old account's token. (Task 1)
4. First-ever connect, where the token directory does not exist yet: it succeeds and creates the directory. (Task 1)
5. The form is submitted twice before a code is entered: completing MFA stores the second submission's credentials. (Task 2)

## Out of Scope

- **Sync running during a reconnect.** `run()` always writes its token copy back when it finishes, so a Garmin call that started before the reconnect can put the old token back over the new one. This race exists today. Suggested follow-up issue: write back only when the token file changed during the call.
- **`ValidateCredentials` / the `validate` subcommand.** It has the same cached-token flaw but no production caller.

---

### Task 1: Validate against an empty token store

**Files:**
- Modify: `internal/garmin/python.go` (`MFASession` comments, `ValidateWithMFA`, `CompleteMFA`; add `promoteTokens` beside `encryptTokenStore`)
- Create: `internal/garmin/python_validate_test.go`
- Modify: `agends.md` (section "Garmin token cache and the profile-fetch trap")

**Interfaces:**
- Consumes: `makeTokenTempDir() (string, error)`, `decryptTokenStore(key, src, dst)`, `tokenFileNames`, `writeMFAScript(t, body) string` (in `python_test.go`), all existing.
- Produces: `promoteTokens(key []byte, srcDir, dstDir string) error`; test helpers `tokenAwareScript`, `forEachKeyMode`, `seedToken`, `storedToken`.

- [ ] **Step 1: Write the regression tests** in `internal/garmin/python_validate_test.go`

```go
package garmin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"efb-connector/internal/crypto"
)

// tokenAwareScript stands in for garmin_fetch.py validate-mfa on top of
// garminconnect 0.3.17 with return_on_mfa=True: a cached token always wins
// over the password, and a rejected one is an error, not a re-login.
const tokenAwareScript = `import json, os, sys
creds = json.loads(sys.stdin.readline())
path = os.path.join(creds["tokenstore"], "garmin_tokens.json")

def reply(status, message=""):
    print(json.dumps({"status": status, "message": message}), flush=True)
    if status != "needs_mfa":
        sys.exit(0 if status == "ok" else 1)

if os.path.exists(path):
    with open(path) as f:
        if json.load(f)["di_token"] == "dead":
            reply("error", "Failed to retrieve social profile")
    reply("ok")
if creds["password"] != "right":
    reply("error", "401 Unauthorized (Invalid Username or Password)")
if creds["email"].startswith("mfa"):
    reply("needs_mfa")
    if json.loads(sys.stdin.readline())["mfa_code"] != "123456":
        reply("error", "Invalid verification code")
with open(path, "w") as f:
    json.dump({"di_token": "new"}, f)
reply("ok")
`

const (
	liveToken = `{"di_token": "live"}`
	deadToken = `{"di_token": "dead"}`
	newToken  = `{"di_token": "new"}`
)

// forEachKeyMode runs fn with and without token encryption.
func forEachKeyMode(t *testing.T, fn func(t *testing.T, key []byte)) {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	t.Run("encrypted", func(t *testing.T) { fn(t, key) })
	t.Run("plaintext", func(t *testing.T) { fn(t, nil) })
}

// seedToken stores token in a new token store the way the provider would.
func seedToken(t *testing.T, key []byte, token string) string {
	t.Helper()
	dir := t.TempDir()
	name, data := "garmin_tokens.json", []byte(token)
	if key != nil {
		enc, err := crypto.Encrypt(data, key)
		if err != nil {
			t.Fatalf("Encrypt: %v", err)
		}
		name, data = name+".enc", enc
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatalf("seed token: %v", err)
	}
	return dir
}

func storedToken(t *testing.T, key []byte, dir string) string {
	t.Helper()
	if key != nil {
		plain := t.TempDir()
		decryptTokenStore(key, dir, plain)
		dir = plain
	}
	data, err := os.ReadFile(filepath.Join(dir, "garmin_tokens.json"))
	if err != nil {
		t.Fatalf("read stored token: %v", err)
	}
	return string(data)
}

func TestValidateWithMFA_TestsSubmittedPassword(t *testing.T) {
	tests := []struct {
		name, cached, password string
		wantErr                error
		wantToken              string
	}{
		{"dead token, right password", deadToken, "right", nil, newToken},
		{"live token, right password", liveToken, "right", nil, newToken},
		{"live token, wrong password", liveToken, "wrong", ErrGarminAuth, liveToken},
		{"dead token, wrong password", deadToken, "wrong", ErrGarminAuth, deadToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			forEachKeyMode(t, func(t *testing.T, key []byte) {
				p := NewPythonGarminProvider(writeMFAScript(t, tokenAwareScript), key)
				defer p.Close()
				store := seedToken(t, key, tt.cached)

				_, err := p.ValidateWithMFA(context.Background(), 7, GarminCredentials{
					Email: "e@example.com", Password: tt.password, TokenStorePath: store,
				})
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("err = %v, want %v", err, tt.wantErr)
				}
				if got := storedToken(t, key, store); got != tt.wantToken {
					t.Errorf("stored token = %s, want %s", got, tt.wantToken)
				}
			})
		})
	}
}

func TestCompleteMFA_ReplacesTokensOnlyOnSuccess(t *testing.T) {
	tests := []struct {
		name, code string // empty code: the user never submits one
		wantToken  string
	}{
		{"right code", "123456", newToken},
		{"wrong code", "000000", liveToken},
		{"abandoned", "", liveToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			forEachKeyMode(t, func(t *testing.T, key []byte) {
				p := NewPythonGarminProvider(writeMFAScript(t, tokenAwareScript), key)
				defer p.Close()
				store := seedToken(t, key, liveToken)

				status, err := p.ValidateWithMFA(context.Background(), 7, GarminCredentials{
					Email: "mfa@example.com", Password: "right", TokenStorePath: store,
				})
				if err != nil || status != "needs_mfa" {
					t.Fatalf("ValidateWithMFA = %q, %v; want needs_mfa", status, err)
				}
				if got := storedToken(t, key, store); got != liveToken {
					t.Errorf("token while the code is pending = %s, want %s", got, liveToken)
				}
				if tt.code == "" {
					p.Close()
				} else if err := p.CompleteMFA(7, tt.code); (err == nil) != (tt.code == "123456") {
					t.Errorf("CompleteMFA(%s) = %v", tt.code, err)
				}
				if got := storedToken(t, key, store); got != tt.wantToken {
					t.Errorf("stored token = %s, want %s", got, tt.wantToken)
				}
			})
		})
	}
}
```

- [ ] **Step 2: Add two tests for `promoteTokens` through `ValidateWithMFA`**, each under `forEachKeyMode`, using `tokenAwareScript` and password `right`:

  - `TestValidateWithMFA_CreatesMissingTokenStore`: `TokenStorePath` is `filepath.Join(t.TempDir(), "7")`, not created. Assert `err == nil` and `storedToken(...) == newToken`.
  - `TestValidateWithMFA_UnwritableTokenStoreFails`: `TokenStorePath` is a path *below a regular file* (works even when tests run as root). Assert `errors.Is(err, ErrGarminUnavailable)` and status `""`.

- [ ] **Step 3: Run the tests and keep the output**

Run: `go test ./internal/garmin -run 'TestValidateWithMFA_(Tests|Creates|Unwritable)|TestCompleteMFA_Replaces' -v`

Expected on unfixed code: every case of `TestValidateWithMFA_TestsSubmittedPassword` and `TestCompleteMFA_ReplacesTokensOnlyOnSuccess` FAILS. The key lines are `err = <nil>, want garmin: authentication failed` (wrong password accepted) and `Failed to retrieve social profile ... want <nil>` (dead token blocks the right password). `UnwritableTokenStoreFails` also FAILS; `CreatesMissingTokenStore` may already pass. This run is the "fails when reverted" proof: paste a summary into the PR.

- [ ] **Step 4: Implement `promoteTokens(key []byte, srcDir, dstDir string) error`**

  - `dstDir == ""`: return nil (nothing to store; existing MFA tests rely on this).
  - Create `dstDir` with mode `0700`. For each name in `tokenFileNames`, read it from `srcDir`; a missing file is an error.
  - With a key: write `<name>.enc` encrypted, then remove any plaintext `<name>` in `dstDir`. Without: write `<name>` as is. Mode `0600`, written to `.tmp` and renamed, as `encryptTokenStore` does.
  - Wrap every error with `ErrGarminUnavailable`, so the handler shows "try again later" and not "invalid credentials". Do not log or return token contents.
  - Leave `encryptTokenStore` as it is: `run()` still wants its log-and-continue behaviour.

- [ ] **Step 5: Use it in `ValidateWithMFA` and `CompleteMFA`**

  - Always create `tmpTokenDir` with `makeTokenTempDir()` and always send it as `stdinCreds.TokenStore`, whatever the key or `TokenStorePath`. Remove `useEncryption`, the `decryptTokenStore` call and the `cleanupLegacyTokens` call from this function (`run()` still does the legacy cleanup).
  - On `ok`: return `promoteTokens(...)`'s error with status `""`, else `"ok"`.
  - On `needs_mfa`: always set `session.tmpTokenDir`, `realTokenDir` and `encryptionKey`.
  - End of `CompleteMFA`: return `promoteTokens(session.encryptionKey, session.tmpTokenDir, session.realTokenDir)`, no longer conditional on a key.
  - Update the three `MFASession` field comments that say the temp dir is empty or unused without encryption. Comment at the temp dir why it starts empty: garminconnect prefers a cached token over the password.

- [ ] **Step 6: Run the package tests**

Run: `go test ./internal/garmin`
Expected: `ok`

- [ ] **Step 7: Document the rule in `agends.md`**: add a bullet to the "Two things to keep in mind" list (now three): interactive validation must start from an empty token store, because garminconnect with a cached token never tries the password; tokens reach the real store only through `promoteTokens` after success.

- [ ] **Step 8: Commit**

```bash
git add internal/garmin/python.go internal/garmin/python_validate_test.go agends.md
git commit -m "Test the submitted Garmin password instead of the cached token"
```

---

### Task 2: Keep the stored credentials until MFA succeeds

**Why this belongs here:** today `needs_mfa` cannot occur while a usable token is cached. After Task 1 it can. The handler overwrites the stored email and password *before* the code is entered, while the old token stays. `POST /sync/trigger` does not check `is_valid`, and `doSync` calls `RevalidateGarminCredentials` after any successful listing. Reproduced with the web test harness: after an abandoned MFA, one manual sync flips the unverified new account to valid.

**Files:**
- Modify: `internal/garmin/provider.go`, `internal/garmin/python.go`, `internal/garmin/mock.go`
- Modify: `internal/web/handlers_credentials.go` (`handleGarminSettingsSave`, `handleGarminMFASubmit`)
- Modify: `internal/database/credentials.go`, `internal/database/db_test.go`
- Modify: `internal/sync/engine_test.go` (mock signature), `internal/garmin/python_test.go` (callers)
- Modify: `openapi.yaml` (`postGarminMFA` description)
- Test: `internal/web/handlers_settings_test.go`, `internal/garmin/python_validate_test.go`

**Interfaces:**
- Consumes: `tokenAwareScript` and `promoteTokens` from Task 1.
- Produces: `CompleteMFA(userID int64, code string) (GarminCredentials, error)` on `GarminProvider`: on success, the credentials passed to the matching `ValidateWithMFA`; on error, the zero value.

- [ ] **Step 1: Write the failing web tests**

```go
// An MFA attempt that never completes must not disturb the connection the
// user already has, nor let a sync vouch for the unverified credentials.
func TestGarminMFA_UnfinishedAttemptKeepsOldCredentials(t *testing.T) {
	for _, submitWrongCode := range []bool{false, true} {
		t.Run(fmt.Sprintf("wrongCode=%v", submitWrongCode), func(t *testing.T) {
			h := newTestHarness(t)
			loginAs(t, h, "mfa-keep@example.com")
			u, err := h.db.GetUserByEmail("mfa-keep@example.com")
			if err != nil {
				t.Fatal(err)
			}
			if err := h.db.SaveGarminCredentials(u.ID, "old@example.com", "old"); err != nil {
				t.Fatal(err)
			}
			h.garmin.SimulateMFA = true
			h.garmin.MFAErr = garmin.ErrGarminAuth

			postForm(t, h, "/settings/garmin", url.Values{"email": {"new@example.com"}, "password": {"new"}})
			if submitWrongCode {
				postForm(t, h, "/settings/garmin/mfa", url.Values{"mfa_code": {"000000"}})
			}

			email, pass, err := h.db.GetGarminCredentials(u.ID)
			if err != nil || email != "old@example.com" || pass != "old" {
				t.Errorf("stored = %q/%q, %v; want the old credentials", email, pass, err)
			}
			if valid, _ := h.db.GetGarminCredentialsValid(u.ID); !valid {
				t.Error("unfinished MFA attempt invalidated the working connection")
			}
		})
	}
}
```

  Also add `TestGarminMFA_SuccessStoresNewCredentials`: same setup with `MFAErr` nil and code `123456`. After the credentials POST the old credentials are still stored; after the code POST, `new@example.com`/`new` are stored and valid, and the redirect goes to `/dashboard`.

- [ ] **Step 2: Write the failing provider test** `TestCompleteMFA_ReturnsLatestSubmission` in `python_validate_test.go`: call `ValidateWithMFA` for user 7 with `mfa-a@example.com`, then with `mfa-b@example.com` (password `right`), then `CompleteMFA(7, "123456")`. Assert `err == nil` and `creds.Email == "mfa-b@example.com"`.

- [ ] **Step 3: Run them**

Run: `go test ./internal/web -run TestGarminMFA_`
Expected: FAIL with `stored = "new@example.com"/"new"`. The provider test does not compile until Step 4.

- [ ] **Step 4: Change `CompleteMFA` to return the credentials** in the interface, both mocks and the real provider. `MFASession` gains `creds GarminCredentials` and drops `realTokenDir` (use `creds.TokenStorePath`). In `MockGarminProvider`, change `mfaPending` to `map[int64]GarminCredentials`. Update the existing callers in the tests.

- [ ] **Step 5: Update the handlers**

  - `handleGarminSettingsSave`: on `needs_mfa`, only redirect to `/settings/garmin/mfa`; write nothing to the database.
  - `handleGarminMFASubmit`: on success, call `SaveGarminCredentials(userID, creds.Email, creds.Password)` in place of `RevalidateGarminCredentials`. Keep the current error flash and redirect.
  - Losing the pending row costs nothing: the subprocess it belongs to does not survive a restart either.

- [ ] **Step 6: Remove what is now unused**: `SaveGarminCredentialsPendingMFA`, `TestSaveGarminCredentialsPendingMFA`, and `garminLastError` if nothing else uses it. Fold the private `saveGarminCredentials` back into `SaveGarminCredentials`, which must still set `is_valid = 1` and `last_error = NULL` on conflict.

- [ ] **Step 7: Update `openapi.yaml`** `postGarminMFA`: on success the credentials are stored and the user is redirected to `/dashboard`; on failure any existing connection is left unchanged.

- [ ] **Step 8: Run everything**

Run: `make test && make lint`
Expected: all packages `ok`, no lint findings.

- [ ] **Step 9: Commit**

```bash
git add internal openapi.yaml
git commit -m "Store Garmin credentials only after MFA succeeds"
```

---

## Before Merging

- [ ] Open the PR with `Fixes #85`, the Task 1 Step 3 output, and the trade-off from the issue: every submit now costs a real SSO login, which Garmin may rate-limit. Keep user details out of the PR text.
- [ ] After deploying, reconnect one real account through the form with a wrong password (refused, sync still works), then with the right one. The tests use a stand-in for garminconnect, so this is the only check against real Garmin.
