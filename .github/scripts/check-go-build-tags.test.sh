#!/usr/bin/env bash
# Tests for `check-go-build-tags.sh`: every tag a Go file needs set is declared by a
# `# gazelle:build_tags` line of its package or a package above it, and the check says what it read.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# script into it, so the script under test is the file CI runs.
#
# Run from anywhere: .github/scripts/check-go-build-tags.test.sh
# CI runs it as //.github/scripts:check_go_build_tags_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-go-build-tags.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name>: a root BUILD.bazel with main's exclude of testdata Go files, and a package
# packages/a that declares natslive.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/packages/a"
  ln -s "$check_script" "$root/.github/scripts/check-go-build-tags.sh"
  printf '# gazelle:exclude **/testdata/**/*.go\n' > "$root/BUILD.bazel"
  printf 'load("//bazel/go:defs.bzl", "go_library")\n\n# gazelle:build_tags natslive\n\ngo_library(name = "a")\n' \
    > "$root/packages/a/BUILD.bazel"
  printf 'package a\n' > "$root/packages/a/a.go"
  echo "$root"
}

# go_file <root> <path> <build line>: a Go file of package x whose constraint is the line.
go_file() {
  mkdir -p "$(dirname "$1/$2")"
  printf '%s\n\npackage x\n' "$3" > "$1/$2"
}

run_check() {
  set +e
  out=$("$1/.github/scripts/check-go-build-tags.sh" 2>&1)
  status=$?
  set -e
}

echo "case: a declared tag"
root=$(fixture declared)
go_file "$root" packages/a/live_test.go '//go:build natslive'
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "says what it read" "$(contains "$out" 'is declared for its package (1 tagged of 2 Go files)')"

echo "case: a new library file whose tag no package declares"
root=$(fixture undeclared-library)
go_file "$root" packages/a/trace.go '//go:build odatrace'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the file, its tag and its package" \
  "$(contains "$out" '^::error file=packages/a/trace.go::packages/a/trace.go: its //go:build line needs odatrace set, which neither packages/a/BUILD.bazel nor')"

echo "case: a tag a package above declares"
root=$(fixture parent)
go_file "$root" packages/a/sub/live_test.go '//go:build natslive && linux'
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: a tag a sibling package declares does not count"
root=$(fixture sibling)
go_file "$root" packages/b/live_test.go '//go:build natslive'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the file" "$(contains "$out" '^::error file=packages/b/live_test.go::')"

echo "case: negated tags, ignored tags, platforms and Go releases need no line"
root=$(fixture not-needed)
go_file "$root" packages/a/n1.go '//go:build !odatrace'
go_file "$root" packages/a/n2.go '//go:build !(odatrace && smoke)'
go_file "$root" packages/a/n3.go '//go:build race && cgo && linux && amd64 && go1.24'
go_file "$root" packages/a/n4.go '//go:build !race && !purego && unix'
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "reads none of them as tagged" "$(contains "$out" '(0 tagged of 5 Go files)')"

echo "case: a tag under two negations is needed"
root=$(fixture double-negation)
go_file "$root" packages/a/d.go '//go:build !(!smoke)'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names smoke" "$(contains "$out" 'packages/a/d.go: its //go:build line needs smoke set')"

echo "case: one side of a disjunction"
root=$(fixture disjunction)
go_file "$root" packages/a/o.go '//go:build natslive || e2e'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names e2e" "$(contains "$out" 'packages/a/o.go: its //go:build line needs e2e set')"
check "does not name natslive" "$(is "$(contains "$out" 'needs natslive set')" false)"

echo "case: files a gazelle:exclude pattern covers"
root=$(fixture excluded)
go_file "$root" packages/a/testdata/fixture/f.go '//go:build odatrace'
printf '# gazelle:exclude guard_test.go\n' >> "$root/packages/a/BUILD.bazel"
go_file "$root" packages/a/guard_test.go '//go:build odatrace'
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "reads neither" "$(contains "$out" '(0 tagged of 1 Go files)')"

echo "case: a tag left undeclared on purpose, in its own place only"
root=$(fixture on-purpose)
go_file "$root" packages/envoy/internal/bus/capture_test.go '//go:build capture'
run_check "$root"
check "exits 0 in its place" "$(is "$status" 0)"
go_file "$root" packages/a/capture_test.go '//go:build capture'
run_check "$root"
check "exits 1 elsewhere" "$(is "$status" 1)"
check "names the file elsewhere" "$(contains "$out" '^::error file=packages/a/capture_test.go::')"

echo "case: only a test file names a tag the two-build servers build under"
root=$(fixture test-only)
printf '# gazelle:build_tags basebuild,twobuild\n' >> "$root/packages/a/BUILD.bazel"
go_file "$root" packages/a/rows_test.go '//go:build twobuild'
go_file "$root" packages/a/base_test.go '//go:build !basebuild'
run_check "$root"
check "exits 0 for test files" "$(is "$status" 0)"
go_file "$root" packages/a/hooks.go '//go:build twobuild && linux'
go_file "$root" packages/a/plain.go '//go:build !basebuild'
run_check "$root"
check "exits 1 for files that are no test" "$(is "$status" 1)"
check "names the file built only under twobuild" \
  "$(contains "$out" '^::error file=packages/a/hooks.go::packages/a/hooks.go: its //go:build line names twobuild, which only test files may name')"
check "names the file a basebuild build leaves out" \
  "$(contains "$out" '^::error file=packages/a/plain.go::packages/a/plain.go: its //go:build line names basebuild')"
check "names no test file" "$(is "$(contains "$out" '_test.go::')" false)"

echo "case: a file that is no test names a two-build tag on a legacy // +build line"
root=$(fixture test-only-legacy)
printf '# gazelle:build_tags basebuild,twobuild\n' >> "$root/packages/a/BUILD.bazel"
go_file "$root" packages/a/rows_test.go '// +build twobuild'
run_check "$root"
check "exits 0 for a test file" "$(is "$status" 0)"
go_file "$root" packages/a/hooks.go '// +build linux,!basebuild'
run_check "$root"
check "exits 1 for a file that is no test" "$(is "$status" 1)"
check "names the file and its // +build line" \
  "$(contains "$out" '^::error file=packages/a/hooks.go::packages/a/hooks.go: its // +build line names basebuild, which only test files may name')"
check "names no test file" "$(is "$(contains "$out" '_test.go::')" false)"

echo "case: no Go file to read"
root=$(fixture empty)
rm "$root/packages/a/a.go"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "says it checked nothing" "$(contains "$out" 'read no Go file outside the gazelle:exclude paths, so it checked nothing')"

summary "check-go-build-tags.sh"
