# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Build Commands

```bash
# Local dev server (mock EFB + Garmin)
make dev

# Build the web server binary
make build

# Run all tests
make test

# Lint
make lint

# Clean build artifacts and local dev DB
make clean

# Start dev server with EFB v2026.1 consent-gate mock active
make dev-consent

# Run tests with coverage and per-function summary
make cover

# Inspect Fly egress IP allocations (debug EFB rate-limit)
make egress-status

# Rotate Fly egress IPv6 pair when EFB rate-limits the deployed IP
make rotate-egress

# Run a single test
go test ./... -run TestName
```

## Project Overview

This is a Go web server (`efb-connector`) that provides a multi-tenant portal for syncing GPS tracks to the Kanu-EFB portal (https://efb.kanu-efb.de/). The server:

1. Authenticates users via magic links (email-based, no passwords)
2. Stores encrypted EFB and Garmin credentials per user in SQLite
3. Syncs GPS tracks from Garmin Connect to Kanu-EFB on a schedule

## Architecture

- `cmd/server/` — main HTTP server binary
- `cmd/efb-probe/` — one-shot CLI for validating EFB login rate-limit detection
- `internal/` — handlers, services, storage
- `tests/integration/` — end-to-end HTTP tests; `tests/openapi/` — spec-vs-routes validator
- `infrastructure/` — Fly.io deployment configs, Grafana dashboards, ops scripts

Bulk sync is fire-and-forget: cron `POST`s `/internal/sync/run-all` (returns `202`), and the server runs per-user sync paced at ~30s/user with jitter. The endpoint must stay non-blocking — long-running work happens in goroutines.

## Authentication

User authentication uses magic links sent via email (Resend API). No passwords stored.

EFB and Garmin credentials are stored encrypted (AES-256-GCM) in the SQLite database.

### Garmin token cache and the profile-fetch trap

Garmin tokens are cached per user, stored encrypted at rest and decrypted into a temp dir for each Python subprocess (`internal/garmin/python.go`, `makeTokenTempDir`). That temp dir **must** have no symlink in its path ancestry: garminconnect >= 0.3.10 rejects such a tokenstore outright, and both the load and the dump fail inside suppressed error handling — so the only symptom is that tokens silently stop caching and every call becomes a full SSO login. `os.MkdirTemp("")` on macOS returns a path under the symlinked `/var`, which is why the temp dir is resolved with `EvalSymlinks`. Linux containers are unaffected (`/tmp` is real), so CI cannot catch a regression here.

`scripts/garmin_fetch.py:_install_profile_tolerance` exists for a related trap. After token auth succeeds, garminconnect fetches the social profile and user settings — neither of which efb-connector reads. Since 0.3.5, `Garmin.login()` catches *any* `GarminConnectAuthenticationError` from that fetch and treats it as "the cached token was rejected": it discards the token and runs a full SSO credential login. `_load_profile_and_settings()` raises that same exception type for a 429 or a 500 as for a genuine 401, so a flaky profile endpoint would burn an SSO login on a perfectly good token on **every** sync — self-reinforcing when the trigger is itself a rate-limit. We therefore swallow **positively-identified transient** failures before `login()` can react — 429, 5xx, and status-less transport errors — and let everything else through so the poisoned-cache recovery still works. Note the cause-less `Invalid profile data found` (endpoint answered three times with a non-dict) is deliberately *not* treated as transient: that is what a session the API tier no longer accepts looks like, and it genuinely wants the re-login.

Three things to keep in mind when touching this:

- **The MFA setup path needs the shim installed explicitly.** `validate_mfa` builds its own client, and since 0.3.5 `resume_login()` runs these same fetches and lets failures propagate. Without it a correct MFA code plus a profile blip raises *past* `client.dump()`, discarding freshly issued tokens so Garmin setup can never complete.
- **Interactive validation must start from an empty token store.** With a cached token, garminconnect never tries the password, so `ValidateWithMFA` gives the subprocess an empty temp dir. Tokens reach the real store only through `promoteTokens`, after success.
- **Never put a bare HTTP status number in the warning.** `classifyError` (`internal/garmin/python.go`) lowercases the whole stderr blob and checks `"429"` *before* its authentication branch, so a tolerated profile blip would make a later genuine auth failure surface as "Garmin temporarily unavailable" instead of prompting for new credentials. The warning prints `rate-limited` / `server-error` / `transport-error` instead.

When triaging "why is this user hitting SSO every run", check for the `keeping cached token` warning on stderr.

### Dead saved logins

`scripts/garmin_fetch.py:_login_tolerating_profile` prints a `LOGIN_REJECTED:` line when the cached token was refused and the fallback sign-in ran out of strategies. `classifyError` checks for that line before its keywords and returns `ErrGarminLoginRejected` together with `ErrGarminUnavailable`, never `ErrGarminAuth`: a real Garmin block looks the same and must not disconnect users. The verdict comes from Python because only it sees the whole exception chain — garminconnect replaces the "strategies exhausted" message when the last strategy got a 429. When Garmin refuses the password outright, the script prints `LOGIN_REFUSED:` instead. That line only matters if an earlier strategy's 429 is in the same output and would hide the refusal: the night then counts as rejected. A refusal without a 429 stays `ErrGarminAuth` and disconnects at once. The markers must not contain `mfa`, `429` or any other keyword `classifyError` matches.

The connection is marked invalid ("please reconnect") after three rejected **nights**, not runs: `daily-sync.yml` can start the run several times a night, so rejections less than 12h apart count once. Only the scheduled run over all users counts. A plain 429 or 5xx neither counts nor resets; the count is cleared by a sync whose Garmin activity listing succeeds (even if that sync fails later) or by a reconnect. The admin listing endpoints do not clear it. If at least 5 users **and** at least 25% of those attempted are rejected in one run, nobody is counted and the run logs `garmin rejected many saved logins in one run; not counting them`.

When the nightly run marks a connection invalid — after the third night, or at once on `ErrGarminAuth` / `ErrGarminMFARequired` — it emails the user once (`garmin_reconnect` template). The email is noted as due in the same database update that marks the connection invalid (`InvalidateGarminCredentialsAndNotify`), so a restart mid-run does not lose it; sending happens at the end of the run. A manual sync that fails sends no email itself, but a nightly run that has already queued the user can fail the same way and send it. The due flag is `garmin_credentials.reconnect_email_due` (migration 0018). It is cleared only after a successful send, so the next nightly run retries a failed one even though it no longer syncs that user. A reconnect also clears the flag. Without `BASE_URL` no email is sent, the flag stays set, and each nightly run with emails waiting logs `garmin reconnect emails not sent: no base URL configured`. Connections that were already invalid before migration 0018 get no email.

The detection depends on garminconnect's wording and internals, and CI does not run the Python tests. Check a version bump with `make test-python` in a venv that has the library; without it the test against the real library is skipped.

## Configuration

The server is configured via environment variables:

| Variable | Description |
|---|---|
| `ENCRYPTION_KEY` | Base64-encoded 32-byte key for credential encryption |
| `RESEND_API_KEY` | Resend API key for sending magic link emails |
| `INTERNAL_SECRET` | Secret for internal/cron API endpoints |
| `BASE_URL` | Public base URL (e.g. `https://efb-connector.sauroter.de`) |
| `PORT` | HTTP listen port (default: `8080`) |
| `DB_PATH` | Path to SQLite database file (default: `efb-connector.db`) |
| `DEV_MODE` | Set to `true` for local dev (mock EFB + Garmin, relaxed env requirements) |
| `RESEND_MANAGEMENT_KEY` | Resend full-access API key for contacts/segments (optional) |
| `RESEND_SEGMENT_ACTIVE` | Resend segment ID for "Active Syncers" (optional) |
| `RESEND_SEGMENT_NEEDS_SETUP` | Resend segment ID for "Needs Setup" users (optional) |
| `EMAIL_FROM` | From-address for magic link emails |
| `FEEDBACK_EMAIL` | Recipient for user feedback submissions |
| `RIVERMAP_API_KEY` | Optional; enables river-section/gauge enrichment from Rivermap |
| `METRICS_PORT` | Prometheus metrics endpoint port (default: `9091`) |
| `DEV_MOCK_EFB_CONSENT` | When `DEV_MODE=true`, set to `1` to start the mock EFB with the v2026.1 consent gate active |

## API Documentation

The full REST API is documented in [`openapi.yaml`](openapi.yaml) (OpenAPI 3.1). A validation test in `tests/openapi/` ensures the spec stays in sync with registered routes — add new endpoints to both `server.go` and `openapi.yaml`.

## Operator endpoints

All `/internal/admin/*` routes require `Authorization: Bearer $INTERNAL_SECRET`. The full list lives in `openapi.yaml`; these are the ones you reach for most often during incident triage:

- `GET /internal/admin/users/{id}/sync-history` — last 50 sync_runs for a user (status, found/synced/failed counters, `error_message`, `raw_count`, `type_keys_seen`).
- `GET /internal/admin/users/{id}/garmin/activities-raw?days=N` — every activity Garmin returns for the user, **bypassing the water-sport filter**. First thing to hit on any "no imports" feedback: it answers "what activity types does this user actually have?" Hits Garmin directly using cached tokens; subject to rate limits. `days` capped at 365.
- `GET /internal/admin/activity-errors?include_body=1` — recent failed activity uploads with EFB response excerpts (capped at 5 stored bodies).
- `POST /internal/admin/users/{id}/debug-upload` — dry-run a single EFB upload using stored credentials, returning the raw EFB response. Does not mutate `synced_activities` or `sync_runs`. Add `?include_trip_form=1` to also get the trip-creation form EFB offers for that track (`form_fields` lists what a save would send) — the tool for "track uploaded but no Fahrt", which `sync_runs` shows as `ActivitiesSynced > 0, TripsCreated = 0`. The form is not submitted, but fetching it clicks "Fahrt neu anlegen" in the user's real account: check `still_unassociated` in the response, because a track EFB has attached a draft to is one the sync will never create a trip for.

## Water-sport filter

`scripts/garmin_fetch.py:is_water_sport` filters Garmin activities to `parentTypeId == 228` plus a hardcoded legacy `typeKey` list. Anything that fails this filter is dropped silently.

Be careful what 228 means: it is Garmin's whole **Water Sports** category. Confirmed by production data to also contain `sailing_v2`, `windsurfing_v2`, `boating_v2`, `wakeboarding_v2` and `surfing_v2` — and confirmed *not* to contain swimming (`open_water_swimming`, `lap_swimming`) or diving (`apnea_diving`, `single_gas_diving`), which Garmin files under their own parents. Python admits everything under 228; narrowing it to what the user actually wants in their logbook happens in Go, via the per-user selection below. (A user reported sailing trips landing in eFB in July 2026 — that was this gap.)

To re-derive that membership without calling Garmin: `sync_runs.type_keys_seen` is recorded pre-filter and `activities_found` post-filter, so a run whose only water-sport candidate is typeKey X reveals whether X passes. Sweep it across users via `GET /internal/admin/users` + `/sync-history`.

**This recipe needs a correction for runs after migration 0014.** `activities_found` is now post-*selection* as well as post-filter, and sailing/windsurf/surfing/motorboat are deselected by default — so those typeKeys look identical to "outside 228" when judged on `activities_found` alone. Always check `excluded_count` too: `found = 0, excluded_count > 0` means the typeKey *did* pass Garmin's filter and was dropped by the user's selection. Judging without it would conclude `sailing_v2` is outside parent 228, the exact opposite of the truth.

Per-user selection: `users.selected_activity_types` (migration 0014) holds the category keys the user wants synced — kayak, canoe, paddle, sup, rowing, whitewater, sailing, windsurf, surfing, motorboat, other_water. **Defaults** (`garmin.DefaultSelectedCategories`, mirrored by the 0014 backfill): paddle sports on, sailing/windsurf/surfing/motorboat off, `other_water` on — we can't tell whether an unnamed water sport is paddling, and losing a real trip is worse than an unwanted one. `internal/garmin/categories.go` owns the keys, their typeKey prefixes, and `CategoryForActivity`, which falls back to `other_water` for any unrecognised typeKey under parent 228, and to a name match for the `match_by_name` activities Garmin files under parent 17. Note that `other_water` is default-**on**: a newly-added Garmin water sport still syncs by default — it just becomes untickable rather than invisible, and `excluded_count` can explain it afterwards. Naming a category is still required to make a new sport off-by-default. `internal/sync/engine.go` applies the selection before GPX download; the per-run drop count lands on `sync_runs.excluded_count`. Activities mapping to no category at all (unknown typeKey *outside* 228) are still kept — never silently drop a paddling activity because the prefix table is stale. Settings UI at `POST /settings/activity-types`.

Adding a category means: key + prefixes in `categories.go`, `activity_type.<key>` in **both** i18n bundles, and the enum in `openapi.yaml`. Decide explicitly whether it belongs in `defaultSelected`; if it does, note that existing users won't get it — the 0014 backfill froze their lists, so only accounts created afterwards pick it up. Anything left out of `defaultSelected` is opt-in for everyone.

Per-user opt-in escape hatch: `users.match_by_name` (column added in migration 0012, default off). When enabled, activities under `parent_type_id == 17` (generic fitness, e.g. Venu 3 "Sonstiges") are accepted if their `activityName` contains a water-sport keyword (Kajak, Kanu, Paddel, Rudern, SUP, kayak, canoe, paddle, row, stand up paddl). The parent-id guard prevents non-water-sport activities tagged with a specific parent from leaking in. Driven through the engine via `garmin.ListOptions.MatchByName` → `garmin_fetch.py --match-by-name`. Settings toggle at `POST /settings/match-by-name`.

Power-user extension: `users.name_keywords` (migration 0015, JSON array) holds the user's own comma-separated words, entered in the same settings form and forwarded as repeated `--name-keyword` flags — only while `match_by_name` is on, under the same parent-17 guard, as plain case-insensitive substrings (`garmin.ParseNameKeywords` / `NameMatchesKeywords` in `internal/garmin/keywords.go`, mirrored by `extra_keywords` in the script). An activity admitted by a user keyword **bypasses the activity-type selection** — the user typed the word, so a "Drachenbootrudern" survives an unticked Rowing — and shows up as `keyword_matched_count` on the `"fetched garmin activities"` log line — log-only, unlike `name_matched_count`/`excluded_count`, so a keyword-admitted activity that bypassed a deselected category is not reconstructible from `sync_runs` once the log has rotated. Prompted by dragon boat recorded as "Sonstiges" (user #310, Sept 2026).

When triaging "0 imports" feedback: the `"fetched garmin activities"` log line carries `raw_count`, `type_keys_seen`, and `name_matched_count`. Same data persists on `sync_runs` so the dashboard's "no matching activities" hint can render historical typeKeys without re-querying Garmin.

