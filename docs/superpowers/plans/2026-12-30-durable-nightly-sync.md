# Durable Nightly Sync Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Run the nightly sync from Fly instead of GitHub's scheduler, and send an email whenever a night is missed or fails.

**Architecture:** A small Go command, `cmd/nightly-sync`, takes over the shell logic in `daily-sync.yml`: kick, poll, re-kick, then check memory headroom. It runs once a day on a scheduled Fly machine in its own app and reports to two Healthchecks.io checks. The GitHub workflow stays as a manual trigger that runs the same command.

**Tech Stack:** Go 1.27 (standard library only), Fly scheduled machines, Healthchecks.io, GitHub Actions.

**Spec:** https://github.com/sauroter/efb-connector/issues/87

## Decisions to confirm

The issue leaves these open. Each has a default below; change them before work starts.

| # | Default | Why |
|---|---|---|
| 1 | Separate Fly app `efb-nightly-sync`, not a second machine in `efb-connector` | In the same app, `make rotate-egress` could restart the wrong machine (it takes `machines[0]`), the headroom query would pick up the small machine's memory, and the scheduler would receive `ENCRYPTION_KEY`. |
| 2 | Go command instead of the existing shell script | The re-kick logic becomes testable in the existing CI, and Fly and GitHub run the same code. |
| 3 | Healthchecks.io, two checks: `nightly-sync` and `nightly-headroom` | With one check, a headroom failure would leave it "down", and a missed run the next night would send no new email. |
| 4 | Period 1 day, grace 6 h | Covers the 3 h run cap plus 3 h of start drift. A missed night alerts about 30 h after the last success, inside the 3-day sync window. Adjust if Task 1 or the first week shows more drift. |
| 5 | Accept Fly's inexact start time | GitHub was inexact too: with cron `0 0 * * *`, the last 12 runs started between 02:41 and 10:29 UTC and took 10–35 min. |
| 6 | Update the scheduler with a script, not on every release | It changes rarely, and `fly deploy` on the main app does not touch it. |

**Constraint: free solutions only.** A scheduled machine that runs about 20 minutes a day costs so little that it is free in practice. An always-on Supercronic machine (about $2.19/month) is ruled out.

**Fallback:** if Task 1 shows that scheduled machines are unsuitable, keep the job on GitHub without a `schedule` trigger and have a free external cron service start it through `workflow_dispatch`. Check that service's limits and token handling first. Tasks 2–4 are unaffected.

## How Fly's scheduled machines behave

- The daily cycle counts from machine creation ([Fly announcement, 2022](https://community.fly.io/t/new-feature-scheduled-machines/7398)), and the first run starts at creation. **Create the machine at about 02:00 UTC**, the hour the sync should run.
- If the host lacks memory at the scheduled time, the machine [does not start](https://community.fly.io/t/scheduled-machine-not-starting-insufficient-memory/14088). No retry is documented, so the missed-run alert is essential, not optional.
- A scheduled machine [cannot be started by hand](https://community.fly.io/t/restart-start-scheduled-machine/23755). Recover a missed night with the Manual Sync workflow.
- `schedule` cannot be set in `fly.toml`, so the deploy script owns it.

## Global Constraints

- Completion contract: a run is complete only if `finished_at` is set **and** `synced + failed >= total_users`. Not in progress without `finished_at` means the server restarted: re-kick.
- Limits, unchanged: poll every 30 s, 60 s per request, 180 min overall, 10 kicks.
- Poll the public `BASE_URL`, never a `.internal` address. Only traffic through Fly's proxy wakes the app machine and keeps it awake.
- Unreadable metrics warn and pass. They never raise an alert.
- The repository is public. Ping URLs, `INTERNAL_SECRET` and `FLY_METRICS_TOKEN` must not appear in code, logs or error messages.
- Ping bodies contain only counts and fixed text, never the server's `error` text, which may contain user data. For the same reason, do not log that text when `GITHUB_ACTIONS=true`, because those logs are public.
- Remove the GitHub `schedule` trigger only after a Fly-driven run has completed.

## Review Focus

1. **Stale success:** the kick fails while the status endpoint still shows an earlier finished run. This must not count as success. (Task 2)
2. **App machine is cold or being deployed:** the kick gets a 502 or a connection error. Retry instead of failing the night. (Task 2)
3. **Proxy returns HTML with status 200:** treat it as a failed poll and keep polling. (Task 2)
4. **Healthchecks.io has a brief outage:** retry the ping, so a good night does not send a false alarm. (Task 3)
5. **Scheduler machine is stopped mid-run:** send `/fail` even though the run's context is cancelled. (Task 4)

## File Structure

| File | Responsibility |
|---|---|
| `internal/nightly/run.go` | Kick, poll and re-kick loop |
| `internal/nightly/headroom.go` | Prometheus queries and thresholds |
| `internal/nightly/ping.go` | Healthchecks.io pings |
| `cmd/nightly-sync/main.go` | Environment, wiring, exit code |
| `infrastructure/scheduler/Dockerfile` | Scheduler image |
| `infrastructure/deploy-scheduler.sh` | Create or update the scheduled machine |

---

### Task 1: Check Fly's scheduling behaviour (operator, about 2 hours, mostly waiting)

Fly's docs do not answer these questions, and the design relies on the answers. Requires `fly auth login`. No code is committed.

- [ ] **Step 1: Create a throwaway hourly machine**

```bash
fly apps create efb-sched-spike --org personal
fly secrets set --stage PROBE=one -a efb-sched-spike
fly machine run alpine:3.22 -a efb-sched-spike --name spike --region fra \
  --schedule hourly --restart no --vm-size shared-cpu-1x --vm-memory 256 --detach \
  -- sh -c 'echo "run $(date -u) probe=$PROBE"; exit 1'
```

- [ ] **Step 2: Update it without starting it**

```bash
fly secrets set --stage PROBE=two -a efb-sched-spike
fly machine update <id> -a efb-sched-spike --env X=1 --skip-start --yes
```

- [ ] **Step 3: After two hourly cycles, read `fly logs -a efb-sched-spike` and `fly machine status <id>`, and record the answers on issue #87**

| Question | Needed answer |
|---|---|
| Are app secrets injected? | First run logs `probe=one` |
| Does an exit code of 1 cause a restart? | No, one log line per cycle |
| Does `--skip-start` avoid a run? | No log line at update time |
| Does the schedule survive the update? | Later runs still happen, with `probe=two` |
| Do runs still follow the creation time? | Yes, within minutes of the same point in each hour |
| Does the update shift the cycle? | Any; if it does, run the deploy script only at the wanted hour |

If secrets or the schedule fail, use the fallback. If only the update misbehaves, make Task 5's script destroy and recreate the machine.

- [ ] **Step 4: Clean up:** `fly apps destroy efb-sched-spike --yes`

---

### Task 2: Run loop

**Files:** Create `internal/nightly/run.go`, `internal/nightly/run_test.go`

**Interfaces — Produces:**

```go
type Config struct {
	BaseURL, Secret string
	Client          *http.Client
	PollInterval    time.Duration // 30s
	RequestTimeout  time.Duration // 60s
	Deadline        time.Duration // 180m
	MaxKicks        int           // 10
	Logger          *slog.Logger
	HideServerError bool          // omit the server's error text from logs
}

type Result struct{ Total, Synced, Failed, Kicks int }

var (
	ErrKickRejected = errors.New("run-all kick rejected")
	ErrServerRun    = errors.New("server reported a run error; see scheduler logs")
	ErrKicksUsedUp  = errors.New("run did not complete within the kick limit")
	ErrDeadline     = errors.New("deadline reached before a complete run")
)

func DefaultConfig(baseURL, secret string, logger *slog.Logger) Config
func Run(ctx context.Context, cfg Config) (Result, error)
```

- [ ] **Step 1: Write the failing tests**

Use an `httptest` server that plays back scripted kick and status responses and counts kicks. Set `PollInterval` to 1 ms.

| Test | Script | Expect |
|---|---|---|
| `TestRun_Completes` | 202; in progress; finished 3+1 of 4 | nil error, `Result{4,3,1,1}` |
| `TestRun_EmptyRunIsComplete` | 202; finished 0 of 0 | nil error |
| `TestRun_FollowsRunInProgress` | 409; finished | nil error, 1 kick |
| `TestRun_RekicksAfterRestart` | 202; in progress; zeroed state without `finished_at`; 202; finished | nil error, 2 kicks |
| `TestRun_KickLimit` | always 202, then zeroed state | `ErrKicksUsedUp`, exactly 10 kicks |
| `TestRun_ServerError` | 202; finished with `error: "boom for a@b.c"` | `ErrServerRun`; `err.Error()` does not contain `boom`; the log does, unless `HideServerError` is set |
| `TestRun_KickUnauthorized` | 401 | `ErrKickRejected`, 1 kick |
| `TestRun_RetriesUnavailableKick` | 502; then 202; finished | nil error, 2 kicks |
| `TestRun_IgnoresStaleFinishedState` | 502 while status shows an old finished run; then 202; in progress; finished with new counts | new counts, 2 kicks |
| `TestRun_ToleratesBadPolls` | 202; 503; `200 <html>`; finished | nil error, 1 kick |
| `TestRun_Deadline` | 202; always in progress; `Deadline` 50 ms | `ErrDeadline` |
| `TestRun_ContextCancelled` | 202; in progress; cancel the parent context | `errors.Is(err, context.Canceled)` |

Also assert that every request carries `Authorization: Bearer <secret>`.

- [ ] **Step 2:** `go test ./internal/nightly/` → fails to compile, `Run` undefined

- [ ] **Step 3: Implement `Run`**

This differs from the shell version in one way. The shell version fails on any kick status other than 202 or 409. Here, connection errors and 5xx responses are retried:

```
accepted := false            // has a kick been accepted since the last reset?
kick():  kicks++ ; accepted = false
         202, 409        -> accepted = true
         5xx, transport  -> log and leave accepted false
         anything else   -> ErrKickRejected
loop until the deadline:
         wait PollInterval
         accepted == false       -> re-kick (ErrKicksUsedUp at the limit)
         poll failed or not JSON -> continue
         in_progress             -> continue
         error != ""             -> log it, return ErrServerRun
         contract satisfied      -> return the result
         otherwise               -> re-kick (ErrKicksUsedUp at the limit)
```

Log each poll's counts. Carry over the workflow comment that explains why `finished_at` decides completion.

- [ ] **Step 4:** `go test -race ./internal/nightly/` → PASS
- [ ] **Step 5: Commit:** `feat: add nightly run loop with re-kick`

---

### Task 3: Headroom check and pings

**Files:** Create `internal/nightly/headroom.go`, `internal/nightly/ping.go` and a `_test.go` file for each

**Interfaces — Produces:**

```go
type HeadroomLevel int
const (HeadroomUnverified HeadroomLevel = iota; HeadroomOK; HeadroomLow; HeadroomCritical)
type Headroom struct { Level HeadroomLevel; Summary string }

const PrometheusURL = "https://api.fly.io/prometheus/personal/api/v1/query"
func CheckHeadroom(ctx context.Context, client *http.Client, queryURL, token string) Headroom

// Ping POSTs body to pingURL, or to pingURL+"/fail" when ok is false. An empty pingURL does nothing.
func Ping(ctx context.Context, client *http.Client, pingURL string, ok bool, body string, retryDelay time.Duration) error
```

- [ ] **Step 1: Write the failing headroom tests** (values are the fake server's MiB and OOM results)

| Case | Level |
|---|---|
| available 200, OOM 0 | `HeadroomOK` |
| available 79 | `HeadroomLow` |
| available 80 | `HeadroomOK` |
| available 32 | `HeadroomLow` |
| available 31 | `HeadroomCritical` |
| available 200, OOM 1 | `HeadroomCritical` |
| no available data, OOM 1 | `HeadroomCritical` |
| 401; timeout; empty result; empty token | `HeadroomUnverified` |

Assert the header is exactly `FlyV1 abc` for both token forms, `abc` and `FlyV1 abc`.

- [ ] **Step 2: Write the failing ping tests**

- Success posts to `/uuid`, failure posts to `/uuid/fail`, and the body arrives unchanged.
- Two 500s followed by a 200 → nil error after 3 attempts.
- Three failures → an error that does not contain the ping URL. Go's `*url.Error` includes the URL, so unwrap it.
- Empty URL → nil error and no request.

- [ ] **Step 3:** `go test ./internal/nightly/` → fails to compile

- [ ] **Step 4: Implement both files**

Copy the three queries from `daily-sync.yml`, keeping the `[4h]` window. Wrap each one so that several machine series give the worst value rather than the first: `max(max_over_time(fly_instance_exit_oom{app="efb-connector"}[4h]))`, `min(min_over_time(fly_instance_memory_mem_available{…}[4h]))`, `max(max_over_time(fly_instance_memory_inactive{…}[4h]))`. `Summary` gives the three values, or says that headroom is unverified.

- [ ] **Step 5:** `go test -race ./internal/nightly/` → PASS
- [ ] **Step 6: Commit:** `feat: add headroom check and dead-man's-switch pings`

---

### Task 4: Command and scheduler image

**Files:** Create `cmd/nightly-sync/main.go`, `cmd/nightly-sync/main_test.go`, `infrastructure/scheduler/Dockerfile`. Modify `.github/workflows/ci.yml`, `.gitignore`.

**Interfaces:**
- Consumes: everything Tasks 2 and 3 produce
- Produces: `func run(ctx context.Context, getenv func(string) string, opts options) int`, where `options` lets tests set the intervals and the Prometheus URL

| Variable | Required | Use |
|---|---|---|
| `BASE_URL`, `INTERNAL_SECRET` | yes | exit 2 if missing |
| `SYNC_PING_URL`, `HEADROOM_PING_URL` | no | unset for manual runs |
| `FLY_METRICS_TOKEN` | no | headroom is unverified without it |

- [ ] **Step 1: Write the failing tests**

| Test | Sync ping | Headroom ping | Exit |
|---|---|---|---|
| complete run, headroom OK | success, body `4 of 4 users processed, 1 failed, 1 kick(s)` | success | 0 |
| kick limit reached | `/fail` | still checked and sent | 1 |
| complete run, headroom critical | success | `/fail` | 1 |
| complete run, headroom low (79 MiB) | success | success, body carries the warning | 0 |
| complete run, metrics return 401 | success | success, body says unverified | 0 |
| context cancelled mid-run | `/fail` | skipped | 1 |
| `INTERNAL_SECRET` missing | `/fail` | skipped | 2 |

- [ ] **Step 2:** `go test ./cmd/nightly-sync/` → FAIL

- [ ] **Step 3: Implement**

`main` uses `signal.NotifyContext` for SIGINT and SIGTERM. Send pings on `context.WithoutCancel(ctx)` with a 20 s timeout, so a cancelled run can still report. Set `Config.HideServerError` when `GITHUB_ACTIONS=true`. A ping that fails after its retries is logged and does not change the exit code. Do not send `/start`: Healthchecks.io would then expect a success within the grace time, which adds a second failure rule for no gain.

- [ ] **Step 4: Write the Dockerfile**

```dockerfile
FROM golang:1.27-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
COPY internal/nightly/ internal/nightly/
COPY cmd/nightly-sync/ cmd/nightly-sync/
RUN CGO_ENABLED=0 go build -o /nightly-sync ./cmd/nightly-sync

FROM alpine:3.22
COPY --from=builder /nightly-sync /nightly-sync
USER nobody
ENTRYPOINT ["/nightly-sync"]
```

Add `/nightly-sync` to `.gitignore`. In `ci.yml`, add a build step next to the existing one: `docker build -f infrastructure/scheduler/Dockerfile -t nightly-sync:test .`

- [ ] **Step 5: Verify:** `make test && make lint` pass, the image builds, and `docker run --rm nightly-sync:test` exits 2 and names the missing variables
- [ ] **Step 6: Commit:** `feat: add nightly-sync command and image`

---

### Task 5: Deploy script

**Files:** Create `infrastructure/deploy-scheduler.sh`. Modify `infrastructure/destroy.sh`, `infrastructure/secrets.sh.example`.

- [ ] **Step 1: Write `deploy-scheduler.sh`** in the style of `deploy.sh`

1. Require `BASE_URL`, `INTERNAL_SECRET`, `SYNC_PING_URL`, `HEADROOM_PING_URL` and `FLY_METRICS_TOKEN`.
2. Create the app `efb-nightly-sync` in org `personal` if it is missing.
3. Set the five secrets with `--stage`.
4. Find the machine named `nightly-sync` through `fly machines list --json`.
5. If it exists, update it without starting a run:

```bash
fly machine update "$ID" -a "$APP_NAME" --dockerfile infrastructure/scheduler/Dockerfile \
  --schedule daily --restart no --skip-start --yes
```

6. Otherwise create it, after printing that this **starts a real sync immediately**:

```bash
fly machine run . -a "$APP_NAME" --name nightly-sync --region fra \
  --dockerfile infrastructure/scheduler/Dockerfile \
  --schedule daily --restart no --vm-size shared-cpu-1x --vm-memory 256 --detach
```

Change to the repository root first, because the build context must be the root. Comment on `--restart no`: scheduled machines default to 3 retries on failure, which would repeat a loop that can already take 180 min.

- [ ] **Step 2:** Make `destroy.sh` destroy `efb-nightly-sync` too, and tolerate it being absent. Add the three new variables to `secrets.sh.example`, with a note that the metrics token comes from `fly tokens create readonly -o personal`.
- [ ] **Step 3: Verify:** `bash -n infrastructure/*.sh`, plus `shellcheck` if installed
- [ ] **Step 4: Commit:** `feat: add scheduler deploy script`

---

### Task 6: Manual-only workflow and docs

**Files:** Modify `.github/workflows/daily-sync.yml`, `CLAUDE.md`, `agends.md`, `README.md`, `infrastructure/README.md`, `fly.toml` (comment), `internal/web/handlers_internal.go` (comments)

- [ ] **Step 1: Reduce the workflow to a manual trigger**

Remove `schedule` and the `headroom-alert` job, and rename the workflow to `Manual Sync`. Keep the filename so its run history stays together. The single job checks out the repository, sets up Go 1.27 and runs `go run ./cmd/nightly-sync` with `BASE_URL`, `INTERNAL_SECRET` and `FLY_METRICS_TOKEN: ${{ secrets.FLY_METRICS_TOKEN || secrets.FLY_API_TOKEN }}`. Do not set the ping URLs: a manual run must not hide a broken schedule.

- [ ] **Step 2: Update the docs**

- `CLAUDE.md`, `agends.md`: the "cron `POST`s" sentence, `cmd/nightly-sync` in the architecture list, and the new variables, marked as scheduler-only
- `infrastructure/README.md`: a "Nightly scheduler" section covering first deploy, updates, logs, rotating `INTERNAL_SECRET` in both apps **and** GitHub, recovering a missed night with the Manual Sync workflow, and what each alert means
- `README.md`: the cap is 180 min, not 120
- `fly.toml`, `handlers_internal.go`: comments that name the GitHub Action or daily-sync workflow

- [ ] **Step 3: Verify:** `make test && make lint`; `git grep -nE 'daily-sync|GitHub Action'` shows no stale claim
- [ ] **Step 4: Commit** and open a **draft** PR containing `Fixes #87`. Do not merge yet: merging removes GitHub's schedule.

---

### Task 7: Rollout and acceptance (operator, before merging)

Until the merge, GitHub's schedule stays active as a backup. If both fire, the server answers 409 during a run and skips users completed in the last 6 h.

- [ ] **Step 1:** Create both Healthchecks.io checks (period 1 day, grace 6 h, email on) and fill in `secrets.sh`.

- [ ] **Step 2: A run completes, and an interrupted run is re-kicked.** Choose a quiet time at least 6 h after the last sync, so that there are users left to process. Create it at about 02:00 UTC, because later runs follow the creation time.

```bash
source infrastructure/secrets.sh && ./infrastructure/deploy-scheduler.sh
fly logs -a efb-nightly-sync
# about 2 min in, while in_progress is true:
fly machine restart <efb-connector machine id> -a efb-connector
```

Also confirm that the main app's `fly.toml` did not leak into the scheduler: `fly machine status <id> -a efb-nightly-sync --display-config` shows no services, mounts, `PORT` or `DB_PATH`, and `fly machines list -a efb-connector` still shows one machine.

Expect a re-kick in the logs, then a complete run, and **both checks green in the Healthchecks.io UI**. Check the UI itself, because the service answers 200 even for an unknown ping URL.

- [ ] **Step 3: A scheduled run completes.** The next day, confirm a run that nobody started. Note its start time on the issue.

- [ ] **Step 4: A skipped run alerts.** Destroy the scheduler machine, set the `nightly-sync` check to period 1 h and grace 1 h, and wait for the email. Restore 1 day and 6 h, then rerun `deploy-scheduler.sh`. This starts another sync, and the same creation-hour rule applies.

- [ ] **Step 5:** Record the evidence for all three on the PR, mark it ready and merge.

- [ ] **Step 6: One week later,** compare the start times. If drift exceeds 3 h, raise the grace time.
