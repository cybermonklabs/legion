#!/usr/bin/env bash
# cancel-runs: the one use of the `gate` job's Actions write in .github/workflows/ci.yaml, the first
# job of each pull_request run, a draft's too, once its decision is made (gate.py): it cancels runs
# of ci.yaml for this run's own pull request, from the list .github/scripts/ci-targets/pr-state.sh
# wrote (runs.json), and no other run (dispatch://INFRA-7964/spec#b-r-ci-gate, "Who cancels, with
# which permission"). It cancels only runs older than this one (a lower run id: run ids rise, and a
# re-run keeps its id), so a newer head's run that GitHub listed between the two reads stays.
#   * A push run cancels each older run of another head that has not ended. Each concurrency group
#     is keyed by the head its event carries, so GitHub's own cancel stops no run of another head;
#     this does, before the run's selection.
#   * A run that decided `held` also cancels each older run of the current head that has not
#     ended, so a hold that came after a run read the labels stops that run's tests too.
#   * A run that decided `stale` cancels nothing: its head is the older one. Nor does a run whose
#     pull request's state could not be read: it cannot tell which head is the older one.
# Every call is one POST actions/runs/<id>/cancel. A run that ended in between answers 409, and a
# fork's run, whose token cannot write, 403; both are notices, since neither leaves a run of this
# pull request's older head testing that the cancel could have stopped. An unread runs.json cancels
# nothing, with a warning. A gate.json or runs.json this cannot read fails the step.
#
# Inputs, from the environment: GH_TOKEN, GITHUB_REPOSITORY, GITHUB_RUN_ID, and
# JOB_TIMEOUT_MINUTES for gh-read.sh's wait.
#
# Usage: cancel-runs.sh <pr-state.sh's directory> <gate.json>
. "$(dirname "${BASH_SOURCE[0]}")/../ci-log-command.sh" || exit "$?"
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/../gh-read.sh"
# shellcheck source=.github/scripts/ci-log-guard.sh
source "$script_dir/../ci-log-guard.sh"

if [ "$#" -ne 2 ]; then
  echo "usage: $0 <pr-state.sh's directory> <gate.json>" >&2
  exit 2
fi
runs=$1/runs.json
gate=$2
for input in GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID; do
  [ -n "${!input:-}" ] || {
    { printf '%s' "cancel-runs.sh needs $input in its environment" | ci_log_command error || exit "$?"; }
    exit 1
  }
done

decision=$(jq -er '.decision' "$gate") || {
  { printf '%s' "cancel-runs.sh: $gate names no decision" | ci_log_command error || exit "$?"; }
  exit 1
}
kind=$(jq -er '.kind' "$gate")
head=$(jq -er '.head' "$gate")
if [ "$decision" = stale ]; then
  echo "cancel-runs.sh: this run's head is no longer the pull request's, so it cancels nothing"
  exit 0
fi
if [ "$(jq -r '.read' "$gate")" != true ]; then
  { printf '%s' "cancel-runs.sh: the pull request's state could not be read, so no run is known to be of an older head and none is cancelled" | ci_log_command warning || exit "$?"; }
  exit 0
fi
if jq -e '.unread? == true' "$runs" > /dev/null 2>&1; then
  { printf '%s' "cancel-runs.sh: the pull request's runs could not be read ($(jq -r .why "$runs")), so none is cancelled" | ci_log_command warning || exit "$?"; }
  exit 0
fi
jq -e 'type == "array"' "$runs" > /dev/null || {
  { printf '%s' "cancel-runs.sh: $runs is no list of runs" | ci_log_command error || exit "$?"; }
  exit 1
}

# The runs to cancel: older runs of another head on a push run, and also the current head's on a hold.
mapfile -t targets < <(jq -r --arg head "$head" --argjson self "$GITHUB_RUN_ID" --arg kind "$kind" --arg decision "$decision" '
  .[] | select(.status != "completed" and .id < $self)
  | select((.head_sha != $head and $kind == "push") or (.head_sha == $head and $decision == "held"))
  | "\(.id) \(.head_sha)"' "$runs")
if [ "${#targets[@]}" -eq 0 ]; then
  echo "cancel-runs.sh: no run of this pull request to cancel"
  exit 0
fi
for target in "${targets[@]}"; do
  id=${target%% *}
  sha=${target#* }
  err=$(mktemp)
  if gh_wait_reset --stderr "$err" gh api -X POST "repos/$GITHUB_REPOSITORY/actions/runs/$id/cancel" > /dev/null; then
    ci_log_guard echo "cancel-runs.sh: cancelled run $id of $sha"
  elif grep -q 'HTTP 409' "$err"; then
    { printf '%s' "cancel-runs.sh: run $(ci_log_first_line <<<"$id") of $(ci_log_first_line <<<"$sha") ended before its cancel" | ci_log_command notice || exit "$?"; }
  elif grep -q 'HTTP 403' "$err"; then
    { printf '%s' "cancel-runs.sh: this run's token may not cancel run $(ci_log_first_line <<<"$id") of $(ci_log_first_line <<<"$sha") (a fork's run holds a read-only token)" | ci_log_command notice || exit "$?"; }
  else
    { printf '%s' "cancel-runs.sh: run $(ci_log_first_line <<<"$id") of $(ci_log_first_line <<<"$sha") was not cancelled: $(ci_log_first_line "$err")" | ci_log_command warning || exit "$?"; }
  fi
  rm -f "$err"
done
