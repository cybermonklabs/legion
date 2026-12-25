#!/usr/bin/env bash
set -uo pipefail

usage='usage: expect-failure.sh <text> -- <command>...'
text=${1:?$usage}
[ "${2:-}" = -- ] && [ "$#" -gt 2 ] || {
  echo "expect-failure.sh: $usage" >&2
  exit 2
}
shift 2
out=$(mktemp "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/expect-failure.XXXXXX")
"$@" >"$out" 2>&1
status=$?
cat "$out"
if [ "$status" -eq 0 ]; then
  echo "expect-failure.sh: the command passed; this control passes only when it fails" >&2
  exit 1
fi
if ! grep -qF -- "$text" "$out"; then
  echo "expect-failure.sh: the command failed (exit $status) without printing: $text" >&2
  exit 1
fi
echo "expect-failure.sh: the command failed (exit $status) and printed: $text"
