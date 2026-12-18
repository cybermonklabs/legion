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
#   * A push run that decided anything but `draft` also cancels each older run of the current head
#     that has not ended and whose gate decided `draft` (pr-state.sh's head-runs.json), which tests
#     nothing: a draft's run has a concurrency group of its own, which the run of its head marked
#     ready does not wait for.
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
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/../gh-read.sh"

if [ "$#" -ne 2 ]; then
  echo "usage: $0 <pr-state.sh's directory> <gate.json>" >&2
  exit 2
fi
runs=$1/runs.json
gate=$2
for input in GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID; do
  [ -n "${!input:-}" ] || {
    echo "::error::cancel-runs.sh needs $input in its environment" >&2
    exit 1
  }
done

decision=$(jq -er '.decision' "$gate") || {
  echo "::error::cancel-runs.sh: $gate names no decision" >&2
  exit 1
}
kind=$(jq -er '.kind' "$gate")
head=$(jq -er '.head' "$gate")
if [ "$decision" = stale ]; then
  echo "cancel-runs.sh: this run's head is no longer the pull request's, so it cancels nothing"
  exit 0
fi
if [ "$(jq -r '.read' "$gate")" != true ]; then
  echo "::warning::cancel-runs.sh: the pull request's state could not be read, so no run is known to be of an older head and none is cancelled"
  exit 0
fi
if jq -e '.unread? == true' "$runs" > /dev/null 2>&1; then
  echo "::warning::cancel-runs.sh: the pull request's runs could not be read ($(jq -r .why "$runs")), so none is cancelled"
  exit 0
fi
jq -e 'type == "array"' "$runs" > /dev/null || {
  echo "::error::cancel-runs.sh: $runs is no list of runs" >&2
  exit 1
}

# The current head's runs whose gate decided `draft`, where pr-state.sh read the head's runs.
drafts='[]'
if [ -f "$1/head-runs.json" ]; then drafts=$(jq -c '[.runs[]? | select(.decision == "draft") | .id]' "$1/head-runs.json"); fi

# The runs to cancel: older runs of another head on a push run, and also the current head's on a
# hold, and its draft runs on a push run that is no draft's.
mapfile -t targets < <(jq -r --arg head "$head" --argjson self "$GITHUB_RUN_ID" --arg kind "$kind" --arg decision "$decision" \
  --argjson drafts "$drafts" '
  .[] | select(.status != "completed" and .id < $self)
  | select((.head_sha != $head and $kind == "push") or (.head_sha == $head and $decision == "held")
    or (.head_sha == $head and $kind == "push" and $decision != "draft" and (.id as $id | any($drafts[]; . == $id))))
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
    echo "cancel-runs.sh: cancelled run $id of $sha"
  elif grep -q 'HTTP 409' "$err"; then
    echo "::notice::cancel-runs.sh: run $id of $sha ended before its cancel"
  elif grep -q 'HTTP 403' "$err"; then
    echo "::notice::cancel-runs.sh: this run's token may not cancel run $id of $sha (a fork's run holds a read-only token)"
  else
    echo "::warning::cancel-runs.sh: run $id of $sha was not cancelled: $(head -n 1 "$err")"
  fi
  rm -f "$err"
done
