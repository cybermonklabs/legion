#!/usr/bin/env bash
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
