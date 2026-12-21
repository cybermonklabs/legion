#!/usr/bin/env bash
set -euo pipefail

control=$1 run_line=$2 message=$3
shift 3
log=$(mktemp "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/control-run.XXXXXXXX")
body=$log.body
trap 'rm -f "$log" "$body"' EXIT
status=0
TIMEFORMAT="control $control: mutant wall=%3R s user=%3U s sys=%3S s"
{ time "$@" >"$log" 2>&1; } || status=$?
cat "$log"
grep -Fvx -- "$run_line" "$log" | grep -vE '^[[:space:]]*(=== [A-Z]+ |--- [A-Z]+: )' >"$body" || true

if ! grep -Fxq -- "$run_line" "$log"; then
  printf 'control %s: UNKNOWN: the run executed no test\n' "$control" >&2
elif [[ $status == 0 ]]; then
  printf 'control %s: the test passed against the mutant\n' "$control" >&2
elif (( status < 124 )) && grep -Fq -- "$message" "$body"; then
  printf 'control %s: caught the expected failure\n' "$control"
  exit 0
else
  printf 'control %s: the test failed with another message\n' "$control" >&2
fi
exit 1
