#!/usr/bin/env bash
# Harness for the checks of the nogo vets (bazel/go/vet.bzl), each over fixtures with a planted
# fault and its control:
#   vet-suite-check.sh  an added Suite entry fails, one with a trailing comment too; a line of no
#                       entry's shape fails; no Suite block fails; a comment on an existing entry
#                       passes, as does the Suite VET_ANALYZERS names;
#   vet-tag-sets.sh     the derived sets pass; a missing set, a missing final empty set and no
#                       output fail, and the failure names the gazelle:build_tags line first.
#
# Run from anywhere: bash bazel/go/vet-checks.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# The reporter of .github/scripts/test-lib.sh, which only the harnesses of //bazel may hold.
PASS=0
FAIL=0
check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $1"
    FAIL=$((FAIL + 1))
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
contains() { grep -q -- "$2" <<< "$1" && echo true || echo false; }
summary() {
  echo
  echo "Results: $PASS passed, $FAIL failed"
  [ "$FAIL" -eq 0 ] || exit 1
  echo "PASS: $1"
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

echo "case: vet-suite-check.sh"
printf 'assign\nprintf\n' > "$work/expected"
suite() {
  printf '%s\n' 'package vet' '' 'var Suite = []*analysis.Analyzer{' "$@" '}' > "$work/vet.go"
  sed -e "s|@@EXPECTED@@|$work/expected|" -e "s|@@SUITE@@|$work/vet.go|" "$script_dir/vet-suite-check.sh" > "$work/suite-check.sh"
  status=0
  out=$(bash "$work/suite-check.sh" 2>&1) || status=$?
}
suite $'\tassign.Analyzer,' $'\tprintf.Analyzer,'
check "the Suite VET_ANALYZERS names passes" "$(is "$status" 0)"
suite $'\tassign.Analyzer,' $'\tprintf.Analyzer, // formatted output'
check "a comment on an existing entry passes" "$(is "$status" 0)"
suite $'\tassign.Analyzer,' $'\tnewcheck.Analyzer,' $'\tprintf.Analyzer,'
check "an added entry fails" "$(is "$status" 1)"
check "and the failure names it" "$(contains "$out" 'newcheck')"
suite $'\tassign.Analyzer,' $'\tnewcheck.Analyzer, // a new default check' $'\tprintf.Analyzer,'
check "an added entry with a trailing comment fails" "$(is "$status" 1)"
suite $'\tassign.Analyzer,' $'\tsomething weird' $'\tprintf.Analyzer,'
check "a line of no entry's shape fails" "$(is "$status" 1)"
check "and the failure quotes the line" "$(contains "$out" 'something weird')"
printf 'package vet\n' > "$work/vet.go"
status=0
out=$(bash "$work/suite-check.sh" 2>&1) || status=$?
check "no Suite block fails" "$(is "$status" 1)"

echo "case: vet-tag-sets.sh"
mkdir -p "$work/tags/bazel/go" "$work/tags/.github/scripts" "$work/tags/mod"
cp "$script_dir/vet-tag-sets.sh" "$work/tags/bazel/go/"
tag_sets() {
  printf '%s' "$1" > "$work/derived"
  printf 'import sys\nsys.stdout.write(open("%s").read())\n' "$work/derived" > "$work/tags/.github/scripts/go_build_tags.py"
  shift
  status=0
  out=$(cd "$work/tags/mod" && bash ../bazel/go/vet-tag-sets.sh //mod:nogo darwin arm64 "$@" 2>&1) || status=$?
}
tag_sets $'-tags=a,b\n-tags=a\n' a,b a
check "the derived sets pass" "$(is "$status" 0)"
tag_sets $'-tags=a,b\n-tags=a\n' a,b
check "a missing set fails" "$(is "$status" 1)"
check "and the failure names the gazelle:build_tags line before the sets" "$(contains "$out" 'gazelle:build_tags')"
tag_sets $'-tags=a\n-tags=\n' a
check "a missing final empty set fails" "$(is "$status" 1)"
tag_sets $'-tags=a\n-tags=\n' a ""
check "a declared final empty set passes" "$(is "$status" 0)"
tag_sets '' a
check "no derived set fails" "$(is "$status" 1)"

summary "the checks of the nogo vets fail on their planted faults and pass their controls"
