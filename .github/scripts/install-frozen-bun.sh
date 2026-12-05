#!/usr/bin/env bash
# Run from the repository root. Pass the time limit in seconds for each attempt.
# The attempts run through retry_fetch (.github/scripts/ci-retry.sh): five, the last starting
# 150 s after the first (dispatch://INFRA-1545, R1). Each attempt has a 5 s kill grace after its
# limit, and retry_fetch's own bound is that kill, so the worst case is
# 5 x (<seconds> + 5) + 150 s. A frozen lockfile that is out of date fails at once: no retry
# changes it.
set -euo pipefail

if [[ $# -ne 1 || ! $1 =~ ^[1-9][0-9]*$ ]]; then
  printf '::error::Usage: %s <positive integer seconds>\n' "${0##*/}" >&2
  exit 2
fi
seconds=$1

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# shellcheck source=.github/scripts/ci-retry.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-retry.sh"
# The attempt log says how many attempts ran and how the last one ended, which names the reason
# below. CI_RETRY_PERMANENT_ERROR ends the ladder at Bun's refusal of a stale lockfile.
status=0
CI_RETRY_ATTEMPT_LOG="$work/attempts" \
  CI_RETRY_PERMANENT_ERROR='error: lockfile had changes, but lockfile is frozen' \
  retry_fetch "the workspace's dependencies" "$((seconds + 5))" -- \
  timeout --verbose --kill-after=5s "${seconds}s" bun install --frozen-lockfile >&2 || status=$?
if [ "$status" -eq 0 ]; then
  exit 0
fi

last=$(tail -n 1 -- "$work/attempts" 2> /dev/null) || last=
attempt=${last#attempt }
attempt=${attempt%% *}
if [ -z "$last" ]; then
  attempt=0
  reason='no attempt ran'
elif [ "$attempt" -lt 5 ]; then
  reason='the frozen lockfile is out of date'
# Bun can exit with either status: 124 when the TERM ends it, 137 when the kill does.
elif [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
  reason="the last attempt reached its $seconds s time limit"
else
  reason='every attempt failed'
fi
printf '::error::bun install --frozen-lockfile failed on attempt %s of 5 (exit %s): %s.\n' \
  "$attempt" "$status" "$reason" >&2
exit "$status"
