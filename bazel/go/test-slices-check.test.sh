#!/usr/bin/env bash
set -euo pipefail

checker=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/test-slices-check.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/test-slices.XXXXXX")
trap 'rm -rf "$work"' EXIT
here=$(uname -s | tr '[:upper:]' '[:lower:]')

file() { printf '%spackage shop\n\nfunc %s(t *testing.T) {}\n' "${2:+//go:build $2$'\n\n'}" "$1" > "$work/$1_test.go"; }
file TestPlain ""
file TestHere "$here"
file TestHereEither "!$here && e2e || (unix && !e2e)"
file TestElsewhere "!$here"
file TestTagged "e2e"
file TestHereTagged "$here && e2e"
file TestPart ""

failed=0
check() {
  local want=$1 message=$2 got=0 out
  shift 2
  printf '%s\n' "$@" > "$work/slice.tests"
  out=$("$checker" "$work/slice.tests" -- "$work" TestPart 2>&1) || got=$?
  if [ "$got" != "$want" ] || [ "$out" != "$message" ]; then
    printf 'slices of %s: exit %d, want %d and %s\n%s\n' "$*" "$got" "$want" "$message" "$out" >&2
    failed=1
  fi
}

check 0 "3 tests, each in one slice" TestPlain TestHere TestHereEither
check 0 "5 tests, each in one slice" TestPlain TestHere TestHereEither TestTagged TestHereTagged
check 1 "TestPlain is in 0 slices, want 1" TestHere TestHereEither
check 1 "TestHere is in 0 slices, want 1" TestPlain TestHereEither
check 1 "TestHereEither is in 0 slices, want 1" TestPlain TestHere
check 1 "TestHere is in 2 slices, want 1" TestPlain TestHere TestHere TestHereEither
check 1 "TestPart is in 1 slices, want 0" TestPlain TestHere TestHereEither TestPart
check 1 "TestGone is in a slice and in no test file" TestPlain TestHere TestHereEither TestGone
exit "$failed"
