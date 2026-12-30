# Durable Nightly Sync Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Start the nightly sync without GitHub's scheduler, and send an email whenever a night is missed or fails.

**Architecture:** cron-job.org calls GitHub's `workflow_dispatch` API once a night and starts the existing workflow. The kick, poll, re-kick and headroom logic stays as it is. A new final job reports the results to two Healthchecks.io checks, which send an email on a failure or a missing report.

**Tech Stack:** GitHub Actions, cron-job.org, Healthchecks.io. No application code changes.

**Spec:** https://github.com/sauroter/efb-connector/issues/87. This plan replaces the issue's step 1 (a scheduled Fly machine). Its goals and "Done when" conditions still apply.

## Why this approach

GitHub disables workflows with a `schedule` trigger after 60 quiet days in a public repository. Its documentation applies that rule to scheduled workflows only, so a workflow without that trigger should not be affected.

| Alternative | Why not |
|---|---|
| Scheduled Fly machine | More work, can skip a night, cannot be started by hand |
| Always-on machine with Supercronic | Not free (about $2.19/month) |
| cron-job.org calls the server directly | Needs a new endpoint, a saved "done tonight" record and a new home for the headroom check |
| Workflow re-enables itself, or dummy commits | Unproven, or clutters the history |

## Global Constraints

- Free services only.
- Do not change the kick, poll and re-kick script or the headroom script.
- The repository is public. The GitHub token and ping URLs must never appear in code, logs, the issue or the PR.
- Only runs started by cron-job.org report to Healthchecks.io. A manual run must not hide a broken schedule.
- Do not merge before Task 3 step 4 has passed: merging removes the current schedule.

## Review Focus

1. **Run cancelled or timed out:** must report a failure, not stay silent. (Task 1 job condition; Task 3 step 4)
2. **Ping secret missing:** the job must fail visibly. (Task 1 script)
3. **Manual run:** must send no ping. (Task 3 step 3)
4. **GitHub token revoked or expired:** cron-job.org gets a 401 and must send an email. (Task 3 step 6)
5. **Headroom alert after a good sync:** must alert without marking the sync as failed. (Task 1, separate checks)

---

### Task 1: Remove the schedule and report results

**Files:** Modify `.github/workflows/daily-sync.yml`

**Interfaces — Produces:** the `workflow_dispatch` input `scheduled` (boolean, default `false`), and the repository secrets `SYNC_PING_URL` and `HEADROOM_PING_URL`

- [ ] **Step 1: Replace the `on:` block**

```yaml
# Started every night by cron-job.org through the workflow_dispatch API, not by
# a `schedule` trigger: GitHub disables scheduled workflows in public repos
# after 60 days without activity (#87). Setup: infrastructure/README.md.
on:
  workflow_dispatch:
    inputs:
      scheduled:
        description: Set by cron-job.org. Reports the result to Healthchecks.io.
        type: boolean
        default: false
```

- [ ] **Step 2: Add the report job at the end**

```yaml
  # Dead-man's switch: Healthchecks.io emails when a ping reports a failure or
  # does not arrive. Two checks, so a headroom alert cannot mask a missed run.
  report:
    runs-on: ubuntu-latest
    needs: [sync, headroom-alert]
    if: always() && inputs.scheduled
    steps:
      - name: Report to Healthchecks.io
        env:
          SYNC_PING_URL: ${{ secrets.SYNC_PING_URL }}
          HEADROOM_PING_URL: ${{ secrets.HEADROOM_PING_URL }}
          SYNC_RESULT: ${{ needs.sync.result }}
          HEADROOM_RESULT: ${{ needs.headroom-alert.result }}
          RUN_URL: ${{ github.server_url }}/${{ github.repository }}/actions/runs/${{ github.run_id }}
        run: |
          rc=0
          report() {
            local name=$1 url=$2 result=$3
            if [ -z "$url" ]; then
              echo "::error::No ping URL configured for $name"
              rc=1
              return
            fi
            [ "$result" = "success" ] || url="$url/fail"
            if curl -fsS --max-time 20 --retry 3 --retry-all-errors -o /dev/null \
              --data-raw "$name: $result $RUN_URL" "$url"; then
              echo "Reported $name: $result"
            else
              echo "::error::Could not report $name"
              rc=1
            fi
          }
          report sync "$SYNC_PING_URL" "$SYNC_RESULT"
          report headroom "$HEADROOM_PING_URL" "$HEADROOM_RESULT"
          exit "$rc"
```

- [ ] **Step 3: Verify**

Run `go run github.com/rhysd/actionlint/cmd/actionlint@latest .github/workflows/daily-sync.yml` and expect no findings. `git diff` must show no change to the two existing scripts.

- [ ] **Step 4: Commit:** `ci: start the nightly sync externally and report the result`

---

### Task 2: Documentation

**Files:** Modify `infrastructure/README.md`, `CLAUDE.md`, `agends.md`

- [ ] **Step 1: Add a "Nightly sync schedule" section to `infrastructure/README.md`** covering:

- the chain: cron-job.org → GitHub workflow → server → Healthchecks.io
- the cron-job.org, token and check settings from Task 3, without any secret values
- manual runs: `gh workflow run daily-sync.yml`
- replacing the GitHub token
- what to do per alert:

| Alert | Look at |
|---|---|
| cron-job.org: job failed | GitHub token, or a GitHub outage |
| Healthchecks: sync failed | The linked workflow run |
| Healthchecks: sync missing | cron-job.org job disabled, or workflow disabled; then start a manual run |
| Healthchecks: headroom failed | The linked run, and #80 |

State that the sync window is 3 days, so a missed night needs a manual run within that time.

- [ ] **Step 2:** In `CLAUDE.md` and `agends.md`, extend the "cron `POST`s `/internal/sync/run-all`" sentence: cron-job.org starts `daily-sync.yml`, which does the POST and polls. Add that a `schedule` trigger must not be put back into that workflow, and why.

- [ ] **Step 3: Verify:** `git grep -n "cron" CLAUDE.md agends.md infrastructure/README.md` shows no outdated claim
- [ ] **Step 4: Commit,** push and open a **draft** PR containing `Fixes #87`

---

### Task 3: Setup, rollout and acceptance (with the operator)

The current schedule stays active until the merge. An overlap is harmless: the server answers 409 during a run and skips users completed in the last 6 hours.

- [ ] **Step 1: Healthchecks.io.** Create the checks `nightly-sync` and `nightly-headroom`: period 1 day, grace 4 hours (3 h run limit plus 1 h margin), email on. Store the URLs; `gh` prompts for each value, which keeps it out of the shell history:

```bash
gh secret set SYNC_PING_URL
gh secret set HEADROOM_PING_URL
```

- [ ] **Step 2: GitHub token.** Create a fine-grained token for `sauroter/efb-connector` only, with **Actions: read and write** and nothing else. Use no expiry: an expired token would cost a night. The trade-off is that a leaked token works until it is revoked.

- [ ] **Step 3: Test from the PR branch**

```bash
gh workflow run daily-sync.yml --ref <branch>                      # manual: report job skipped, no ping
gh workflow run daily-sync.yml --ref <branch> -f scheduled=true    # both checks turn green
```

Check the Healthchecks.io page itself, because the service answers 200 even for an unknown ping URL.

- [ ] **Step 4: Test an interrupted run, a failure and a skipped run**

| Test | How | Expect |
|---|---|---|
| Interrupted | At least 6 h after the last sync, start with `scheduled=true`. While `in_progress` is true, run `fly machine restart <id> -a efb-connector` | Log shows a re-kick, then the run completes |
| Failed | Start with `scheduled=true`, then `gh run cancel <run id>` | Failure email. Start a new run afterwards to turn the check green |
| Skipped | After a success, set the `nightly-sync` check to period 1 h and grace 1 h and start nothing | Email after about 2 hours. Restore 1 day and 4 h |

- [ ] **Step 5: cron-job.org.** Enable two-factor login on the account, then create the job:

| Setting | Value |
|---|---|
| URL | `https://api.github.com/repos/sauroter/efb-connector/actions/workflows/daily-sync.yml/dispatches` |
| Method | `POST` |
| Schedule | Daily at 02:17, time zone UTC |
| Header | `Authorization: Bearer <token>` |
| Header | `Accept: application/vnd.github+json` |
| Header | `Content-Type: application/json` |
| Body | `{"ref":"<branch>","inputs":{"scheduled":"true"}}` |
| Notifications | On failure, and when the job is disabled |

Use "Test run" and confirm that a workflow run starts. Leave the job on the branch for one night and confirm a complete run that nobody started.

- [ ] **Step 6: Test the token alarm.** Put a wrong token in the job, use "Test run", and confirm that it is shown as failed (401). A test run may not send the email; if it does not, let one scheduled execution fail by moving the time a few minutes ahead. Restore the token and the time.

- [ ] **Step 7: Merge.** Record the evidence on the PR without tokens or URLs. Merge, then immediately change the job's body to `"ref":"master"`, because the branch may be deleted. Use "Test run" once more.

- [ ] **Step 8:** The next morning, confirm that the nightly run completed on `master` and both checks are green.
