#!/usr/bin/env bash
set -euo pipefail

control=$1 run_line=$2 message=$3
shift 3
log=$(mktemp "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/control-run.XXXXXXXX")
raw=$log.raw
body=$log.body
trap 'rm -f "$log" "$raw" "$body"' EXIT
status=0
TIMEFORMAT="control $control: mutant wall=%3R s user=%3U s sys=%3S s"
{ time "$@" >"$raw" 2>&1; } || status=$?
LC_ALL=C awk '
  index($0, "\033") == 0 { sub(/^\026/, ""); gsub(/[\016\017]/, ""); print; next }
  {
    out = ""; n = length($0); i = substr($0, 1, 1) == "\026" ? 2 : 1
    for (; i <= n; i++) {
      c = substr($0, i, 1)
      if (c == "\033" && i < n) { i++; out = out substr($0, i, 1) }
      else if (c != "\016" && c != "\017") out = out c
    }
    print out
  }' "$raw" >"$log"
cat "$log"
grep -Fvx -- "$run_line" "$log" | grep -vE '^[[:space:]]*(=== [A-Z]+ |--- [A-Z]+: )' >"$body" || true
missing=0
while IFS= read -r want; do
  grep -Fq -- "$want" "$body" || missing=1
done <<<"$message"

if ! grep -Fxq -- "$run_line" "$log"; then
  printf 'control %s: UNKNOWN: the run executed no test\n' "$control" >&2
elif [[ $status == 0 ]]; then
  printf 'control %s: the test passed against the mutant\n' "$control" >&2
elif (( status < 124 )) && (( missing == 0 )); then
  printf 'control %s: caught the expected failure\n' "$control"
  exit 0
else
  printf 'control %s: the test failed with another message\n' "$control" >&2
fi
exit 1
