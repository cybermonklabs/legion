#!/usr/bin/env bash
set -euo pipefail

checker=${1:?the path of untagged-sources.sh}
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/untagged.XXXXXX")
trap 'rm -rf "$work"' EXIT

run() {
  local case_name=$1 want=$2 line=$3 says=${4:-} got=0 said
  printf '%s\n\npackage a\n' "$line" >"$work/a_test.go"
  printf 'package a\n' >"$work/b.go"
  printf '%s\n' "$work/b.go" "$work/a_test.go" >"$work/listing"
  rm -f "$work/out"
  said=$("$checker" e2e api.test "$work/listing" "$work/out" 2>&1) || got=$?
  if [ "$got" != "$want" ]; then
    printf '%s: exit %d, want %d\n%s\n' "$case_name" "$got" "$want" "$said" >&2
    return 1
  fi
  if [ "$want" -eq 0 ] && [ ! -f "$work/out" ]; then
    printf '%s: passed and wrote no file\n' "$case_name" >&2
    return 1
  fi
  if [ "$want" -ne 0 ] && [ -e "$work/out" ]; then
    printf '%s: refused and wrote its file\n' "$case_name" >&2
    return 1
  fi
  if [ -n "$says" ] && [[ $said != *"$says"* ]]; then
    printf '%s: says no "%s":\n%s\n' "$case_name" "$says" "$said" >&2
    return 1
  fi
}

run plain 0 '// Package a is plain.'
run alone 1 '//go:build e2e' "$work/a_test.go"
run among 1 '//go:build linux && (e2e || simparts)' "$work/a_test.go"
run negated 1 '//go:build !e2e' "$work/a_test.go"
run tab 1 $'//go:build\te2e' "$work/a_test.go"
run indented 1 '  //go:build e2e' "$work/a_test.go"
run old-form 1 '// +build linux,e2e' "$work/a_test.go"
run old-form-closed-up 1 '//+build e2e' "$work/a_test.go"
run byte-order-mark 1 $'\xEF\xBB\xBF//go:build e2e' "$work/a_test.go"
run other-tag 0 '//go:build simparts'
run longer-tag 0 '//go:build e2e_slow || note2e2e'
run prose 0 '// The e2e tag is not in a build line here.'

printf '//go:build e2e\n\npackage a\n' | tee "$work/a_test.go" >"$work/b.go"
said=$("$checker" e2e api.test "$work/listing" "$work/out" 2>&1) || true
[[ $said == *$'\n  '"$work/b.go"$'\n  '"$work/a_test.go"$'\n'* ]] || { echo "two files that name the tag: $said" >&2; exit 1; }

got=0
: >"$work/listing"
"$checker" e2e api.test "$work/listing" "$work/out" 2>/dev/null || got=$?
[ "$got" -eq 2 ] || { echo "an empty listing: exit $got, want 2" >&2; exit 1; }
printf '%s\n' "$work/absent.go" >"$work/listing"
got=0
"$checker" e2e api.test "$work/listing" "$work/out" 2>/dev/null || got=$?
[ "$got" -eq 2 ] || { echo "a file that is not there: exit $got, want 2" >&2; exit 1; }
