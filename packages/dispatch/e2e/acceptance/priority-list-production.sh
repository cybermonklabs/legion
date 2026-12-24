#!/usr/bin/env bash

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=<deployed Dispatch> DISPATCH_TOKEN=<agent bearer> MERGE_SHA=<merge commit> \
         LOGGING_PROJECT=<project of the container logs> [FLEET_SINCE=<time> FLEET_COMMIT=<commit>] \
         [PROBE_ID=<id> PROBE_AT=<time> PROBE_STOPPED=<value>] [BEFORE_DEPLOY=1] \
         priority-list-production.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN; each time as
       this script prints one, YYYY-MM-DDTHH:MM:SSZ)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL MERGE_SHA LOGGING_PROJECT
read_bearer
require_commands curl gcloud gh jq od sleep sort

# shellcheck disable=SC2031 # the DISPATCH_URL `cli` exports is its own; this one is the caller's
readonly base="${DISPATCH_URL%/}"
readonly merge="$MERGE_SHA"
[[ "$merge" =~ ^[0-9a-f]{40}$ ]] || cannot_measure "MERGE_SHA is $merge, not a commit's 40 hex digits"
case "${BEFORE_DEPLOY:-}" in
  '') before_deploy=0 ;;
  1) before_deploy=1 ;;
  *) cannot_measure "BEFORE_DEPLOY is $BEFORE_DEPLOY: only 1 sets it" ;;
esac
readonly before_deploy

readonly forms=(page open whole)
declare -rA title=([page]='the page of 50' [open]='the open list' [whole]='the whole list')
readonly max_time_s=60 fleet_wait_s=10800
readonly agent_prefix=priority-list-production probe_route=/api/v1/issues

work_dir
trap 'rm -rf "$work"' EXIT
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

probe_first_answer() {
  local issues
  issues="$(jq 'if type == "array" then length else (.issues | length) end' "$work/body" 2>/dev/null)" ||
    issues=0
  if [[ ! "$issues" =~ ^[0-9]+$ ]] || ((issues == 0)); then
    printf '%s: the first answer of GET %s holds no issue, so its time shows nothing\n' \
      "${title[$1]}" "${probe_path[$1]}"
    exit 1
  fi
}

if ((before_deploy)); then wanted=no; else wanted=yes; fi
readonly wanted

probe_numbers
probe_inputs
if ((replay)); then
  probe_replays
else
  fleet_serves_merge "$fleet_wait_s"
  readonly fleet

  largest_priority
  readonly priority open_issues

  quoted="$(q "$priority")"
  declare -rA probe_path=(
    [page]="/api/v1/issues?advances=$quoted&limit=50"
    [open]="/api/v1/issues?advances=$quoted&open=true"
    [whole]="/api/v1/issues?advances=$quoted"
  )
  send_probe
fi
readonly probe_id probe_at probe_at_s stopped

probe_sent
readonly stopped_form

probe_lines

failed=0
probe_verdicts

((failed == 0)) || exit 1
probe_waits
if ((again_s)); then
  printf 'read again at or after %s with %s\n' "$(stamp "$again_s")" "$again_with"
  exit 3
fi
