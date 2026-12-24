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
# A Go test binary run with -test.v=test2json, as bazel/go/wrapper.sh runs every public Go test,
# marks its output for go tool test2json (Go's testing package, chattyPrinter and escapeWriter):
# ^V starts each framing line (=== RUN, --- FAIL, ...), ^O and ^N enclose an error's text, and ^[
# escapes any of those four bytes in the test's own output. Decode them, so the run line and the
# message match the plain text they name.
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
