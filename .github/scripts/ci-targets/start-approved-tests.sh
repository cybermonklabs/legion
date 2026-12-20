#!/usr/bin/env bash
# start-approved-tests: the one job of .github/workflows/ci-approved.yaml, after an approving
# review of a pull request of this repository. A pull request's run of ci.yaml tests its head only
# while an approving review stands (gate.py), so a head pushed before the approval was gated
# `unapproved`. This re-runs that run of the pull request's current head: its new attempt's gate
# reads the approval and tests the head, and its event stays pull_request, so its ci-ok is the
# head's under the same check name, workflow and event, which is how GitHub keys a head's required
# checks
# (docs/solutions/github/a-head-is-green-by-the-newest-run-of-each-check-name-workflow-and-event-INFRA-256.md).
# The tests themselves never run in this workflow's pull_request_review event.
#
# Each round reads the pull request (pr-state.sh --head-runs) and asks gate.py approved what to do:
# nothing (no approval, a hold, a draft, a head tested or under test); re-run the head's newest run
# whose gate tested nothing; cancel that run first where it has not ended (it tests nothing, so the
# cancel loses nothing, and a run that has not ended cannot be re-run), wait for it to end, then
# re-run it; or wait for a run of the head that has not decided, whose gate reads the approval, and
# read again, up to WAIT_MINUTES. Its writes are POST actions/runs/<id>/cancel and /rerun, for that
# one run, this job's only use of actions: write. A failed job of this workflow starts no test: a
# re-run of that failed job does.
#
# Inputs, from the environment: GH_TOKEN, GITHUB_REPOSITORY, GITHUB_EVENT_PATH, GITHUB_RUN_ID,
# RUNNER_TEMP, JOB_TIMEOUT_MINUTES (gh-read.sh's wait), WAIT_MINUTES (default 60), WAIT_SECONDS
# between rounds (default 60: a round reads three to five times) and END_SECONDS, how long a
# cancelled run may take to end (default: until WAIT_MINUTES ends; a measured cancel took 10m40s).
#
# Usage: start-approved-tests.sh
. "$(dirname "${BASH_SOURCE[0]}")/../ci-log-command.sh" || exit "$?"
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/../gh-read.sh"
# shellcheck source=.github/scripts/ci-log-guard.sh
source "$script_dir/../ci-log-guard.sh"

for input in GH_TOKEN GITHUB_REPOSITORY GITHUB_EVENT_PATH GITHUB_RUN_ID RUNNER_TEMP; do
  [ -n "${!input:-}" ] || {
    { printf '%s' "start-approved-tests.sh needs $input in its environment" | ci_log_command error || exit "$?"; }
    exit 1
  }
done
dir=$(mktemp -d "$RUNNER_TEMP/ci-approved.XXXXXX")
deadline=$(($(date +%s) + ${WAIT_MINUTES:-60} * 60))

# post <cancel|rerun> <run> <why>: one write to the run; a refusal fails the job.
post() {
  local err
  err=$(mktemp)
  if gh_wait_reset --stderr "$err" gh api -X POST "repos/$GITHUB_REPOSITORY/actions/runs/$2/$1" > /dev/null; then
    return 0
  fi
  if [ "$1" = cancel ] && grep -q 'HTTP 409' "$err"; then
    return 0
  fi
  { printf '%s' "start-approved-tests.sh: run $2 was not sent $1 ($(ci_log_first_line "$err")): $3; re-run this job" | ci_log_command error || exit "$?"; }
  exit 1
}

# ended <run>: waits for the run to end, up to the job's deadline (or END_SECONDS); fails the job where it does not.
ended() {
  local until status
  until=$deadline
  if [ -n "${END_SECONDS:-}" ]; then until=$(($(date +%s) + END_SECONDS)); fi
  while :; do
    status=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$1" --jq .status) || status=unread
    [ "$status" = completed ] && return 0
    if [ "$(date +%s)" -ge "$until" ]; then
      { printf '%s' "start-approved-tests.sh: run $1 did not end after its cancel (status $(ci_log_first_line <<<"$status")); re-run this job" | ci_log_command error || exit "$?"; }
      exit 1
    fi
    sleep 10
  done
}

while :; do
  "$script_dir/pr-state.sh" --head-runs "$dir"
  answer=$("$script_dir/gate.py" approved --state "$dir/pr-state.json" --head-runs "$dir/head-runs.json")
  action=$(jq -r '.action' <<< "$answer")
  why=$(jq -r '.why' <<< "$answer")
  run=$(jq -r '.run // empty' <<< "$answer")
  case $action in
    none)
      echo "start-approved-tests.sh: nothing to start: $why" | ci_log_guard tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
      exit 0
      ;;
    fail)
      { printf '%s' "start-approved-tests.sh: $(ci_log_first_line <<<"$why"); re-run this job" | ci_log_command error || exit "$?"; }
      exit 1
      ;;
    cancel-rerun | rerun)
      if [ "$action" = cancel-rerun ]; then
        post cancel "$run" "$why"
        ended "$run"
      fi
      post rerun "$run" "$why"
      echo "start-approved-tests.sh: re-ran run $run ($GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$run): $why" |
        tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
      exit 0
      ;;
    wait)
      if [ "$(date +%s)" -ge "$deadline" ]; then
        { printf '%s' "start-approved-tests.sh: still waiting after ${WAIT_MINUTES:-60} minutes: $why; re-run this job" | ci_log_command error || exit "$?"; }
        exit 1
      fi
      echo "start-approved-tests.sh: waiting: $why"
      sleep "${WAIT_SECONDS:-60}"
      ;;
    *)
      { printf '%s' "start-approved-tests.sh: gate.py approved answered $(ci_log_first_line <<<"$answer")" | ci_log_command error || exit "$?"; }
      exit 1
      ;;
  esac
done
