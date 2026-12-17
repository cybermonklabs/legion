#!/usr/bin/env bash
# start-approved-tests: the one job of .github/workflows/ci-approved.yaml, after an approving
# review of a pull request of this repository. A pull request's run of ci.yaml tests its head only
# while an approving review stands (targets.py gate), so a head pushed before the approval was
# gated `unapproved`. This re-runs that run of the pull request's current head: its new attempt's
# targets reads the approval and tests the head, and its event stays pull_request, so its ci-ok is
# the head's under the same check name, workflow and event, which is how GitHub keys a head's
# required checks
# (docs/solutions/github/a-head-is-green-by-the-newest-run-of-each-check-name-workflow-and-event-INFRA-256.md).
# The tests themselves never run in this workflow's pull_request_review event.
#
# Each round reads the pull request (pr-state.sh --head-runs) and asks targets.py approved what to
# do: nothing (no approval, a hold, a draft, a head tested or under test), re-run the head's newest
# run whose gate tested nothing, or wait for a run of the head that has not decided or not ended,
# then read again, up to WAIT_MINUTES. A re-run is POST actions/runs/<id>/rerun, this job's one use
# of actions: write.
#
# Inputs, from the environment: GH_TOKEN, GITHUB_REPOSITORY, GITHUB_EVENT_PATH, GITHUB_RUN_ID,
# RUNNER_TEMP, JOB_TIMEOUT_MINUTES (gh-read.sh's wait), WAIT_MINUTES (default 20) and
# WAIT_SECONDS between rounds (default 60: a round reads three to five times).
#
# Usage: start-approved-tests.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/../gh-read.sh"

for input in GH_TOKEN GITHUB_REPOSITORY GITHUB_EVENT_PATH GITHUB_RUN_ID RUNNER_TEMP; do
  [ -n "${!input:-}" ] || {
    echo "::error::start-approved-tests.sh needs $input in its environment" >&2
    exit 1
  }
done
dir=$(mktemp -d "$RUNNER_TEMP/ci-approved.XXXXXX")
deadline=$(($(date +%s) + ${WAIT_MINUTES:-20} * 60))

while :; do
  "$script_dir/pr-state.sh" --head-runs "$dir"
  answer=$("$script_dir/targets.py" approved --state "$dir/pr-state.json" --head-runs "$dir/head-runs.json")
  action=$(jq -r '.action' <<< "$answer")
  why=$(jq -r '.why' <<< "$answer")
  run=$(jq -r '.run // empty' <<< "$answer")
  case $action in
    none)
      echo "start-approved-tests.sh: nothing to start: $why" | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
      exit 0
      ;;
    fail)
      echo "::error::start-approved-tests.sh: $why; a push, or a re-run of the head's ci.yaml run, starts its tests"
      exit 1
      ;;
    rerun)
      err=$(mktemp)
      if gh_wait_reset --stderr "$err" gh api -X POST "repos/$GITHUB_REPOSITORY/actions/runs/$run/rerun" > /dev/null; then
        echo "start-approved-tests.sh: re-ran run $run ($GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$run): $why" |
          tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
        exit 0
      fi
      echo "::error::start-approved-tests.sh: run $run was not re-run ($(head -n 1 "$err")): $why"
      exit 1
      ;;
    wait)
      if [ "$(date +%s)" -ge "$deadline" ]; then
        echo "::error::start-approved-tests.sh: still waiting after ${WAIT_MINUTES:-20} minutes: $why; a push, or a re-run of the head's ci.yaml run, starts its tests"
        exit 1
      fi
      echo "start-approved-tests.sh: waiting: $why"
      sleep "${WAIT_SECONDS:-60}"
      ;;
    *)
      echo "::error::start-approved-tests.sh: targets.py approved answered $answer" >&2
      exit 1
      ;;
  esac
done
