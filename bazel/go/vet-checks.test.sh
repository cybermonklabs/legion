#!/usr/bin/env bash
# Harness for the checks of the nogo vets (bazel/go/vet.bzl), each over fixtures with a planted
# fault and its control:
#   vet-suite-check.sh  an added Suite entry fails, one with a trailing comment too; a line of no
#                       entry's shape fails; no Suite block fails; a comment on an existing entry
#                       passes, as does the Suite VET_ANALYZERS names;
#   vet-tag-sets.sh     the derived sets pass; a missing set, a missing final empty set and no
#                       output fail, and the failure names the gazelle:build_tags line first;
#   tree_aggregates.py  a go_vet's lists checked behind a comment before its name; stale libraries,
#                       a removed data list (which write puts back), a private library no visible
#                       binary embeds, a tree with no go_vet and a .go file no Go target compiles
#                       (a planted //go:build newtag file) each fail; a race test's twin is the
#                       only twin a twins = "race_or_tagged" vet holds.
#
# Run from anywhere: bash bazel/go/vet-checks.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
aggregates=$(cd "$script_dir/.." && pwd)/tree_aggregates.py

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

echo "case: tree_aggregates.py, the go_vet lists"
root=$work/agg
mkdir -p "$root/mod/a" "$root/mod/cmd/tool" "$root/mod/a/testdata" "$root/mod/_ignored" "$root/mod/nested"
for file in mod/a/a.go mod/a/a_test.go mod/cmd/tool/main.go mod/a/testdata/fixture.go mod/_ignored/old.go mod/nested/nested_test.go; do
  printf 'package x\n' > "$root/$file"
done
# A Go module of its own below the tree, which go's ./... from the tree does not reach.
printf 'module example.invalid/nested\n' > "$root/mod/nested/go.mod"
printf 'mod\nmod/a\nmod/cmd/tool\n' > "$root/packages"
printf '%s\n' 'go_library rule //mod/a:a' 'go_test rule //mod/a:a_test' 'go_test rule //mod/a:a_test_vet' \
  'go_test rule //mod/a:b_test_vet' 'go_library rule //mod/cmd/tool:tool_lib' 'go_binary rule //mod/cmd/tool:tool' \
  'go_binary rule //mod/cmd/tool:other' > "$root/vet-targets"
printf '%s\n' 'mod //mod/a:a' 'mod //mod/cmd/tool:tool' 'mod //mod/cmd/tool:other' > "$root/vet-visible"
binaries() {
  printf '{"type":"RULE","rule":{"name":"//mod/cmd/tool:tool","attribute":[{"name":"embed","stringListValue":[%s]}]}}\n' "$1" > "$root/binaries"
  printf '{"type":"RULE","rule":{"name":"//mod/cmd/tool:other","attribute":[{"name":"embed","stringListValue":[]}]}}\n' >> "$root/binaries"
}
binaries '"//mod/cmd/tool:tool_lib"'
printf '//mod/a:a_test\n' > "$root/race-or-tagged"
printf '%s\n' //mod/a:a.go //mod/a:a_test.go //mod/cmd/tool:main.go > "$root/sources"
written='go_vet(
    # a comment before the name
    name = "nogo",
    data = [
        "//mod/a:a_test_vet",
        "//mod/a:b_test_vet",
    ],
    libraries = [
        "//mod/a",
        "//mod/cmd/tool",
    ],
    scope = ["..."],
    variants = {"host": [""]},
)

go_vet(
    name = "nogo_host",
    data = [
        "//mod/a:a_test_vet",
    ],
    libraries = [
        "//mod/a",
        "//mod/cmd/tool",
    ],
    scope = ["..."],
    twins = "race_or_tagged",
    variants = {"host": [""]},
)
'
aggregate() {
  status=0
  out=$(cd "$root" && python3 "$aggregates" "$1" packages vet-targets vet-visible binaries race-or-tagged sources mod 2>&1) || status=$?
}
without() { python3 -c 'import sys; s = sys.stdin.read(); assert sys.argv[1] in s; sys.stdout.write(s.replace(sys.argv[1], "", 1))' "$1"; }
printf '%s' "$written" > "$root/mod/BUILD.bazel"
aggregate check
check "lists as written, a comment before a name among them, pass" "$(is "$status" 0)"
check "a twins = \"race_or_tagged\" vet holds the race test's twin alone" "$(is "$out" "")"
printf '%s' "$written" | without $'        "//mod/cmd/tool",\n' > "$root/mod/BUILD.bazel"
aggregate check
check "stale libraries behind the comment fail" "$(is "$status" 1)"
check "and the failure names the go_vet and its libraries" "$(contains "$out" "//mod:nogo's libraries")"
printf '%s' "$written" | without $'    data = [\n        "//mod/a:a_test_vet",\n        "//mod/a:b_test_vet",\n    ],\n' > "$root/mod/BUILD.bazel"
aggregate check
check "a removed data list fails" "$(is "$status" 1)"
aggregate write
aggregate check
check "and write puts it back" "$(is "$status" 0)"
printf '%s' "$written" > "$root/mod/BUILD.bazel"
binaries ''
aggregate check
check "a private library no visible binary embeds fails" "$(is "$status" 1)"
check "and the failure names the library" "$(contains "$out" '//mod/cmd/tool:tool_lib is visible to no go_vet')"
binaries '"//mod/cmd/tool:tool_lib"'
printf 'filegroup(name = "x")\n' > "$root/mod/BUILD.bazel"
aggregate check
check "a tree with no go_vet fails" "$(is "$status" 1)"
printf '%s' "$written" > "$root/mod/BUILD.bazel"
printf '//go:build newtag\n\npackage a\n' > "$root/mod/a/new.go"
aggregate check
check "a .go file no Go target compiles fails" "$(is "$status" 1)"
check "and the failure names the file and the gazelle:build_tags line" "$(contains "$out" 'mod/a/new.go is in no Go target.s srcs.*gazelle:build_tags')"
check "testdata, directories go ignores and a module of its own below the tree are not asked for" "$(is "$(contains "$out" 'fixture.go\|old.go\|nested_test.go')" false)"
rm "$root/mod/a/new.go"
aggregate check
check "without it, the check passes again" "$(is "$status" 0)"

summary "the checks of the nogo vets fail on their planted faults and pass their controls"
