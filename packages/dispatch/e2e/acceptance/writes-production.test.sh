#!/usr/bin/env bash
# The test of writes-production.sh: each case runs the look on LOG_FILE, the log entries of
# fixtures/writes-production-lines.txt (or a file of its own), reaches nothing past the host, and
# holds its exact stdout and exit code.
#
# The fixture holds, for POST /api/v1/issues/{key}/comments: an entry whose quoted user agent
# carries `status=200 elapsed_ms=1 bytes=1 db_ms=1 db_calls=1 db_wait_ms=1` before the handler's
# own run (status=201 elapsed_ms=3000 db_calls=60), so a look that reads the first run reads a p95
# of 120 and passes; one entry written twice, as Cloud Logging's paged read can, so a look that
# counts lines reads n=5; an entry of a session whose user agent carries ` caller_kind=user `; and
# entries of other routes, one whose user agent carries the comment route's head.
#
# Usage: bash packages/dispatch/e2e/acceptance/writes-production.test.sh

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly look="$here/writes-production.sh" lines="$here/fixtures/writes-production-lines.txt"
scratch="$(mktemp -d)"
readonly scratch
trap 'rm -rf "$scratch"' EXIT
readonly window='from=2026-12-12T00:00:00Z to=2026-12-13T00:00:00Z'
readonly comments='POST /api/v1/issues/{key}/comments' read_mark='PUT /api/v1/me/documents/{id}/read'
failed=0

# case NAME WANT-EXIT WANT-STDOUT VAR=VALUE...: runs the look with only VAR=VALUE..., PATH and
# TMPDIR in its environment, and the window of the fixture; its exit code must be WANT-EXIT and
# its stdout WANT-STDOUT, whole.
case_() {
  local name="$1" want_code="$2" want="$3" code=0
  shift 3
  env -i PATH="$PATH" TMPDIR="$scratch" FROM=2026-12-12T00:00:00Z TO=2026-12-13T00:00:00Z \
    "$@" bash "$look" >"$scratch/out" 2>"$scratch/err" || code=$?
  if [[ "$code" == "$want_code" && "$(<"$scratch/out")" == "$want" ]]; then
    printf 'PASS: %s\n' "$name"
    return
  fi
  failed=1
  printf 'FAIL: %s: exit %s, want %s\n  stdout:\n%s\n  want:\n%s\n  stderr:\n%s\n' "$name" "$code" \
    "$want_code" "$(<"$scratch/out")" "$want" "$(<"$scratch/err")"
}

# refused NAME WANT-STDERR VAR=VALUE...: the look exits 2 and its stderr holds WANT-STDERR.
refused() {
  local name="$1" want="$2" code=0
  shift 2
  env -i PATH="$PATH" TMPDIR="$scratch" "$@" bash "$look" >"$scratch/out" 2>"$scratch/err" || code=$?
  if [[ "$code" == 2 && "$(<"$scratch/err")" == *"$want"* ]]; then
    printf 'PASS: %s\n' "$name"
    return
  fi
  failed=1
  printf 'FAIL: %s: exit %s, want 2 with %s on stderr\n  stderr:\n%s\n' "$name" "$code" "$want" \
    "$(<"$scratch/err")"
}

case_ "every caller: the handler's run, each entry once" 1 \
  "$comments caller=all $window n=4 ok=75.0 p50=80 p95=3000 p99=3000 db_calls_p50=37 db_calls_p95=60 db_share=0.69 verdict=OVER" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=all MIN_N=4

case_ "people: the caller_kind after the path, not the user agent's" 1 \
  "$comments caller=user $window n=2 ok=100.0 p50=40 p95=3000 p99=3000 db_calls_p50=37 db_calls_p95=60 db_share=0.90 verdict=OVER" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=user MIN_N=2

case_ "fewer lines than MIN_N: UNKNOWN, never PASS" 2 \
  "$comments caller=user $window n=2 ok=100.0 p50=40 p95=3000 p99=3000 db_calls_p50=37 db_calls_p95=60 db_share=0.90 verdict=UNKNOWN: 2 lines, fewer than 200" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=user

case_ "a route at its limits passes" 0 \
  "$read_mark caller=user $window n=3 ok=100.0 p50=20 p95=30 p99=30 db_calls_p50=8 db_calls_p95=9 db_share=0.90 verdict=PASS" \
  LOG_FILE="$lines" ROUTES="$read_mark" CALLER=user MIN_N=3

case_ "a route with no line: UNKNOWN: 0 lines" 2 \
  "POST /api/v1/no-such-route caller=all $window n=0 ok=- p50=- p95=- p99=- db_calls_p50=- db_calls_p95=- db_share=- verdict=UNKNOWN: 0 lines, fewer than 200" \
  LOG_FILE="$lines" ROUTES='POST /api/v1/no-such-route' CALLER=all

case_ "an OVER exits 1 beside an UNKNOWN and a PASS" 1 \
  "$read_mark caller=all $window n=3 ok=100.0 p50=20 p95=30 p99=30 db_calls_p50=8 db_calls_p95=9 db_share=0.90 verdict=PASS
POST /api/v1/no-such-route caller=all $window n=0 ok=- p50=- p95=- p99=- db_calls_p50=- db_calls_p95=- db_share=- verdict=UNKNOWN: 0 lines, fewer than 3
$comments caller=all $window n=4 ok=75.0 p50=80 p95=3000 p99=3000 db_calls_p50=37 db_calls_p95=60 db_share=0.69 verdict=OVER" \
  LOG_FILE="$lines" ROUTES="$read_mark;POST /api/v1/no-such-route;$comments" CALLER=all MIN_N=3

# An entry of the route without its run of timings, and a line that is not an entry.
head -n 1 "$lines" | sed 's/ status=201 .*//' >"$scratch/untimed.txt"
refused "an entry of the route without its timings cannot measure" \
  "a line of $comments holds no run of its timings" \
  LOG_FILE="$scratch/untimed.txt" ROUTES="$comments" CALLER=all FROM=2026-12-12T00:00:00Z \
  TO=2026-12-13T00:00:00Z
head -n 1 "$lines" | cut -f 3 >"$scratch/text-only.txt"
refused "a line without its timestamp and insertId cannot measure" "not an entry" \
  LOG_FILE="$scratch/text-only.txt" ROUTES="$comments" CALLER=all FROM=2026-12-12T00:00:00Z \
  TO=2026-12-13T00:00:00Z

# A week of production holds tens of thousands of lines of a route: 20,000 entries, whose sorted
# values pass a pipe's buffer, with elapsed_ms and db_calls each 1 to 20,000.
awk -v route="${comments#POST }" 'BEGIN {
  for (i = 1; i <= 20000; i++)
    printf "2026-12-12T11:00:00.%09dZ\tbulk%011d\ttime=2026-12-12T11:00:00Z level=INFO msg=\"dispatch: request\" method=POST route=%s path=/api/v1/issues/INFRA-9/comments caller_kind=session caller=s host=h address=a peer=p user_agent=envoy-client/1 status=201 elapsed_ms=%d bytes=500 db_ms=0 db_calls=%d db_wait_ms=0 roster_wait_ms=0\n", i, i, route, i, i
}' >"$scratch/bulk.txt"
case_ "a week's count of lines" 1 \
  "$comments caller=all $window n=20000 ok=100.0 p50=10000 p95=19000 p99=19800 db_calls_p50=10000 db_calls_p95=19000 db_share=0.00 verdict=OVER" \
  LOG_FILE="$scratch/bulk.txt" ROUTES="$comments" CALLER=all

refused "CALLER is all or user" "CALLER is everyone, not all or user" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=everyone FROM=2026-12-12T00:00:00Z TO=2026-12-13T00:00:00Z
refused "a route is a method and a template" "ROUTES holds 'post /api/v1/issues'" \
  LOG_FILE="$lines" ROUTES='post /api/v1/issues' CALLER=all FROM=2026-12-12T00:00:00Z TO=2026-12-13T00:00:00Z
refused "one window" "give one window: FROM and TO, or MERGE_SHA and HOURS" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=all FROM=2026-12-12T00:00:00Z TO=2026-12-13T00:00:00Z HOURS=24
refused "a time as the look prints one" "FROM is 2026-12-12, not a time" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=all FROM=2026-12-12 TO=2026-12-13T00:00:00Z
refused "a window that holds a second" "the window from 2026-12-13T00:00:00Z to 2026-12-12T00:00:00Z is empty" \
  LOG_FILE="$lines" ROUTES="$comments" CALLER=all FROM=2026-12-13T00:00:00Z TO=2026-12-12T00:00:00Z

exit "$failed"
