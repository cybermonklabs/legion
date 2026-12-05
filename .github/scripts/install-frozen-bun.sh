#!/usr/bin/env bash
# Run from the repository root. Pass the time limit in seconds for each attempt.
# The attempts run through retry_fetch (.github/scripts/ci-retry.sh): a transient fault (a 503, a
# dropped connection, an attempt past its limit) is retried at R1's floor, five attempts, the last
# starting 150 s after the first, and one that lasts fails after the fifth (dispatch://INFRA-1545,
# R1). Each attempt has a 5 s kill grace after its limit, and retry_fetch's own bound is that
# kill, so the worst case is 5 x (<seconds> + 5) + 150 s. An answer no retry changes fails at the
# attempt that got it: a frozen lockfile that is out of date, a 404, 401 or 403 from the
# registry, or a tarball that fails its integrity check, each Bun's own line in retry_fetch's
# default pattern. .github/scripts/ci-retry.test.sh drives this script against a stand-in bun.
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
# below.
status=0
CI_RETRY_ATTEMPT_LOG="$work/attempts" \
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
  reason="an answer no retry changes, which retry_fetch's ::error:: above names"
# Bun can exit with either status: 124 when the TERM ends it, 137 when the kill does.
elif [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
  reason="the last attempt reached its $seconds s time limit"
else
  reason='every attempt failed'
fi
printf '::error::bun install --frozen-lockfile failed on attempt %s of 5 (exit %s): %s.\n' \
  "$attempt" "$status" "$reason" >&2
exit "$status"
