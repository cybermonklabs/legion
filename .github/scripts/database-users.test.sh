#!/usr/bin/env bash
# Tests for `database-users.sh`: the Go packages whose tests use a Postgres database, by its two
# rules (a test binary that depends on a testdb package, and a test file that names one of the four
# database variables), over the four modules, in the shape the measurement of dispatch://INFRA-7830
# reads, and refused when go cannot list all of them. Each case is a row of that plan's trace, U1 to
# U8, and says which.
#
# Rows U1 to U6 and U8 build a small repository under a temporary directory: the real script
# symlinked to .github/scripts/database-users.sh, so the script under test is the file CI runs, and
# the four modules at their paths here, with their module paths and their go.work files resolved as
# here, and a stand-in for each testdb package. No module requires anything outside the tree (the
# infra module reaches envoy through its go.work and a replace of ../), so every go command runs
# with GOPROXY=off, no GOFLAGS and GOTOOLCHAIN=local, and reads no network and no module cache.
#
# Row U7 runs the script over this repository, with the caller's go and environment, and holds its
# output to .github/scripts/testdata/database-users/6fe28d84.txt: the 100 packages of commit
# 6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1, which the script never writes. They were derived before
# the script existed, by commands independent of it:
#
#   git archive 6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1 | tar -x -C <dir>
#   # in <dir>/<module>, for each of packages/daemon, packages/envoy, packages/envoy/infra, tools:
#   go list -e -test -deps -f '{{.ImportPath}}{{"\t"}}{{join .Deps " "}}' ./... |
#     awk -F'\t' '$1 ~ /\.test$/ && $2 ~ /internal\/testpg\/testdb( |$|\[)/ {sub(/\.test$/,"",$1); print $1}'
#   # with the module paths github.com/sjawhar/legion/daemon and github.com/sjawhar/envoy mapped to
#   # packages/daemon and packages/envoy: 95 packages; then 5 more:
#   grep -rlE 'DISPATCH_TEST_DATABASE_URL|BROKER_TEST_DATABASE_URL|LEGION_TEST_PG_DSN|DISPATCH_BENCH_DATABASE_URL' \
#     --include='*_test.go' <module> | xargs -n1 dirname
#   # and the two lists together, through sort -u.
#
# Its SHA-256, the 100 lines each ended by a newline, is
# 89c4b1bde10b93096a8dbf0aac9a8a707a084e7ddd9a44c91770da5abd852cc8, which U7 checks first.
#
# Run from anywhere: .github/scripts/database-users.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
users_script="$script_dir/database-users.sh"
repo=$(cd "$script_dir/../.." && pwd)
inventory="$repo/.github/scripts/testdata/database-users/6fe28d84.txt"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

envoy_testdb=github.com/sjawhar/envoy/internal/testpg/testdb
daemon_testdb=github.com/sjawhar/legion/daemon/internal/testpg/testdb

# gofile <path> <line>...: a file of those lines, its directory made first.
gofile() {
  local path=$1
  shift
  mkdir -p "$(dirname "$path")"
  printf '%s\n' "$@" >"$path"
}

# importer <path> <package clause> <import path>: a test file at <path> whose test calls Open of
# the package at <import path>, imported under the name x.
importer() {
  gofile "$1" "package $2" '' 'import (' '	"testing"' '' "	x \"$3\"" ')' '' \
    'func TestUses(t *testing.T) { _ = x.Open() }'
}

# naming <path> <package clause> <text>: a test file at <path> whose test reads the variable the
# text names, as a test that opens the server a variable names does.
naming() {
  gofile "$1" "package $2" '' 'import (' '	"os"' '	"testing"' ')' '' \
    "func TestNames(t *testing.T) { _ = os.Getenv(\"$3\") }"
}

# tree <name>: a repository under $work/<name> shaped as this one is for the script. Echoes its
# root. Its modules, each with a package internal/plain whose test imports no testdb and names no
# variable (neither rule lists it):
#   packages/daemon       github.com/sjawhar/legion/daemon, in the root go.work, as here, with the
#                         stand-in internal/testpg/testdb
#   packages/envoy        github.com/sjawhar/envoy, its own go.work, with the stand-in
#                         internal/testpg/testdb
#   packages/envoy/infra  github.com/sjawhar/envoy/infra, its own go.work over . and .., and envoy
#                         replaced by ../ in its go.mod, as here
#   tools                 github.com/sjawhar/legion/tools, its own go.work
tree() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts"
  ln -s "$users_script" "$root/.github/scripts/database-users.sh"
  gofile "$root/go.work" 'go 1.21' '' 'use (' '	./packages/daemon' '	./packages/envoy' ')'
  gofile "$root/packages/daemon/go.mod" 'module github.com/sjawhar/legion/daemon' '' 'go 1.21'
  gofile "$root/packages/envoy/go.mod" 'module github.com/sjawhar/envoy' '' 'go 1.21'
  gofile "$root/packages/envoy/go.work" 'go 1.21' '' 'use .'
  gofile "$root/packages/envoy/infra/go.mod" 'module github.com/sjawhar/envoy/infra' '' 'go 1.21' '' \
    'require github.com/sjawhar/envoy v0.0.0' '' 'replace github.com/sjawhar/envoy => ../'
  gofile "$root/packages/envoy/infra/go.work" 'go 1.21' '' 'use (' '	.' '	..' ')'
  gofile "$root/tools/go.mod" 'module github.com/sjawhar/legion/tools' '' 'go 1.21'
  gofile "$root/tools/go.work" 'go 1.21' '' 'use .'
  gofile "$root/packages/daemon/internal/testpg/testdb/testdb.go" 'package testdb' '' \
    'func Open() string { return "daemon" }'
  gofile "$root/packages/envoy/internal/testpg/testdb/testdb.go" 'package testdb' '' \
    'func Open() string { return "envoy" }'
  local module
  for module in packages/daemon packages/envoy packages/envoy/infra tools; do
    gofile "$root/$module/internal/plain/plain.go" 'package plain' '' 'func Open() string { return "plain" }'
    gofile "$root/$module/internal/plain/plain_test.go" 'package plain' '' 'import "testing"' '' \
      'func TestPlain(t *testing.T) { _ = Open() }'
  done
  echo "$root"
}

# users <directory> <script> [<argument>...]: runs <script>, as given, from <directory>, with the
# go of this machine alone (no proxy, no flags, no other toolchain, and the tree's own go.work
# files, whatever GOWORK the caller has). Sets out (its standard output) and status; its standard
# error goes to $work/stderr, which err prints.
users() {
  local from=$1 script=$2
  shift 2
  set +e
  out=$(cd "$from" && env -u GOWORK GOFLAGS= GOPROXY=off GOTOOLCHAIN=local "$script" "$@" 2>"$work/stderr")
  status=$?
  set -e
}
err() { cat "$work/stderr"; }

# listed <directory>: true when the last run's standard output holds that line.
listed() { grep -qxF -- "$1" <<<"$out" && echo true || echo false; }

echo "case U1: a tree of the four modules, each with one database user, lists all four"
root=$(tree u1)
importer "$root/packages/daemon/internal/store/store_test.go" store "$daemon_testdb"
importer "$root/packages/envoy/internal/dispatch/api/api_test.go" api "$envoy_testdb"
# infra reaches envoy's testdb across the module boundary, through its go.work.
importer "$root/packages/envoy/infra/internal/rig/rig_test.go" rig "$envoy_testdb"
naming "$root/tools/models/runner/runner_test.go" runner LEGION_TEST_PG_DSN
users "$root" "$root/.github/scripts/database-users.sh"
check "exits 0" "$(is "$status" 0)"
check "lists the user of each module, and nothing else" "$(is "$out" "packages/daemon/internal/store
packages/envoy/infra/internal/rig
packages/envoy/internal/dispatch/api
tools/models/runner")"
check "prints nothing on standard error" "$(is "$(err)" "")"

echo "case U2: a direct import of each testdb package lists its package"
root=$(tree u2)
importer "$root/packages/envoy/internal/direct/direct_test.go" direct_test "$envoy_testdb"
importer "$root/packages/daemon/internal/direct/direct_test.go" direct "$daemon_testdb"
# testdb's own test binary depends on testdb compiled again with its tests, a dependency written
# `<path> [<path>.test]`.
gofile "$root/packages/envoy/internal/testpg/testdb/testdb_test.go" 'package testdb' '' 'import "testing"' '' \
  'func TestOpen(t *testing.T) { _ = Open() }'
users "$root" "$root/.github/scripts/database-users.sh" --rule
check "exits 0" "$(is "$status" 0)"
check "an external test importing envoy's testdb lists its package by deps" \
  "$(contains "$out" '^packages/envoy/internal/direct	deps$')"
check "an internal test importing the daemon's testdb lists its package by deps" \
  "$(contains "$out" '^packages/daemon/internal/direct	deps$')"
check "testdb's own tests, whose binary depends on testdb [testdb.test], list it by deps" \
  "$(contains "$out" '^packages/envoy/internal/testpg/testdb	deps$')"
check "and the daemon's testdb, which has no test, is not listed" \
  "$(is "$(contains "$out" '^packages/daemon/internal/testpg/testdb')" false)"

echo "case U3: a package reaching testdb only through a wrapper is listed, and an .Imports reading drops it"
# The shape of the daemon's internal/blockers, whose test calls testpg.ClonePool, which imports
# testdb: the test imports the wrapper alone.
root=$(tree u3)
gofile "$root/packages/daemon/internal/testpg/testpg.go" 'package testpg' '' \
  "import \"$daemon_testdb\"" '' 'func ClonePool() string { return testdb.Open() }'
gofile "$root/packages/daemon/internal/blockers/mirror_test.go" 'package blockers' '' 'import (' '	"testing"' '' \
  '	"github.com/sjawhar/legion/daemon/internal/testpg"' ')' '' 'func TestMirror(t *testing.T) { _ = testpg.ClonePool() }'
naming "$root/packages/envoy/internal/named/named_test.go" named DISPATCH_TEST_DATABASE_URL
users "$root" "$root/.github/scripts/database-users.sh" --rule
check "exits 0" "$(is "$status" 0)"
check "the test that imports the wrapper alone lists its package by deps" \
  "$(contains "$out" '^packages/daemon/internal/blockers	deps$')"
check "the wrapper, which has no test, is not listed" \
  "$(is "$(contains "$out" '^packages/daemon/internal/testpg	')" false)"
# The negative control: the same script reading each test binary's direct imports.
rm "$root/.github/scripts/database-users.sh"
sed 's/\.Deps/.Imports/g' "$users_script" >"$root/.github/scripts/database-users.sh"
chmod +x "$root/.github/scripts/database-users.sh"
check "the copy reads .Imports where the script reads .Deps" \
  "$(is "$(grep -c '\.Deps' "$root/.github/scripts/database-users.sh" || true):$(contains "$(cat "$root/.github/scripts/database-users.sh")" '{{join \.Imports " "}}')" "0:true")"
users "$root" "$root/.github/scripts/database-users.sh"
check "the copy still runs and lists the package the name rule finds" \
  "$(is "$status:$out" "0:packages/envoy/internal/named")"
check "and drops the package that reaches testdb through the wrapper" \
  "$(is "$(listed packages/daemon/internal/blockers)" false)"

echo "case U4: each variable named in a test file lists its package, and nothing else does"
root=$(tree u4)
naming "$root/packages/envoy/internal/a/a_test.go" a DISPATCH_TEST_DATABASE_URL
# An external test package's file is one of XTestGoFiles.
naming "$root/packages/envoy/internal/b/b_test.go" b_test BROKER_TEST_DATABASE_URL
# A whole word in a comment counts, as in packages/envoy/testpool, whose test names
# LEGION_TEST_PG_DSN only in a comment.
gofile "$root/packages/daemon/internal/c/c_test.go" 'package c' '' 'import "testing"' '' \
  '// The caller sets LEGION_TEST_PG_DSN to the server this test reads.' \
  'func TestC(t *testing.T) {}'
naming "$root/tools/bench/bench_test.go" bench DISPATCH_BENCH_DATABASE_URL
# Not users: a variable in a file that is no test file, a longer word holding a variable's name,
# and a test file a build constraint keeps out of the default build.
gofile "$root/packages/envoy/internal/config/config.go" 'package config' '' 'import "os"' '' \
  'func DSN() string { return os.Getenv("LEGION_TEST_PG_DSN") }'
gofile "$root/packages/envoy/internal/config/config_test.go" 'package config' '' 'import "testing"' '' \
  'func TestDSN(t *testing.T) { _ = DSN() }'
naming "$root/packages/envoy/internal/partial/partial_test.go" partial MY_LEGION_TEST_PG_DSN_X
gofile "$root/packages/envoy/internal/tagged/tagged_test.go" '//go:build e2e' '' 'package tagged' '' \
  'import (' '	"os"' '	"testing"' ')' '' 'func TestTagged(t *testing.T) { _ = os.Getenv("DISPATCH_TEST_DATABASE_URL") }'
users "$root" "$root/.github/scripts/database-users.sh" --rule
check "exits 0" "$(is "$status" 0)"
check "DISPATCH_TEST_DATABASE_URL in an internal test file lists its package by name" \
  "$(contains "$out" '^packages/envoy/internal/a	name$')"
check "BROKER_TEST_DATABASE_URL in an external test file lists its package by name" \
  "$(contains "$out" '^packages/envoy/internal/b	name$')"
check "LEGION_TEST_PG_DSN in a test file's comment lists its package by name" \
  "$(contains "$out" '^packages/daemon/internal/c	name$')"
check "DISPATCH_BENCH_DATABASE_URL in a test file lists its package by name" \
  "$(contains "$out" '^tools/bench	name$')"
check "a variable in a file that is no test file lists nothing" "$(is "$(contains "$out" 'internal/config')" false)"
check "a package with neither a testdb nor a variable is not listed" "$(is "$(contains "$out" 'internal/plain')" false)"
check "a longer word holding LEGION_TEST_PG_DSN lists nothing" "$(is "$(contains "$out" 'internal/partial')" false)"
check "a test file the default build leaves out lists nothing" "$(is "$(contains "$out" 'internal/tagged')" false)"
check "and those four are the whole list" "$(is "$(cut -f1 <<<"$out")" "packages/daemon/internal/c
packages/envoy/internal/a
packages/envoy/internal/b
tools/bench")"

echo "case U5: a package go list -e reports with an error fails the run, named"
root=$(tree u5)
importer "$root/packages/envoy/internal/user/user_test.go" user "$envoy_testdb"
gofile "$root/packages/envoy/internal/broken/broken.go" 'package broken' '' \
  'import "github.com/sjawhar/envoy/internal/missing"' '' 'var X = missing.X'
users "$root" "$root/.github/scripts/database-users.sh"
check "an import no module provides exits 1" "$(is "$status" 1)"
check "and prints nothing on standard output" "$(is "$out" "")"
check "naming the module and that the list would be incomplete" \
  "$(contains "$(err)" '^database-users.sh: packages/envoy: go list -e reports an error for 1 package(s), so the list would be incomplete:$')"
check "naming the package go reports, with go's reason" \
  "$(contains "$(err)" '^  github.com/sjawhar/envoy/internal/missing: internal/broken/broken.go:3:8: .*github.com/sjawhar/envoy/internal/missing')"
check "and the package whose import it is" \
  "$(contains "$(err)" '^    imported by github.com/sjawhar/envoy/internal/broken$')"
root=$(tree u5-parse)
importer "$root/packages/daemon/internal/user/user_test.go" user "$daemon_testdb"
gofile "$root/packages/daemon/internal/garbled/garbled_test.go" 'package garbled' '' 'func ('
users "$root" "$root/.github/scripts/database-users.sh"
check "a test file that does not parse exits 1" "$(is "$status" 1)"
check "and prints nothing on standard output" "$(is "$out" "")"
check "naming its test binary and go's reason" \
  "$(contains "$(err)" '^  github.com/sjawhar/legion/daemon/internal/garbled.test: internal/garbled/garbled_test.go:3:.*expected')"

echo "case U6: the output's shape: repository-relative, sorted, unique, testdata left out, and --rule"
root=$(tree u6)
# packages/envoy/internal/Q sorts before internal/a in the C locale, and after it in most others.
importer "$root/packages/envoy/internal/z/z_test.go" z "$envoy_testdb"
importer "$root/packages/envoy/internal/Q/q_test.go" q "$envoy_testdb"
naming "$root/packages/envoy/internal/a/a_test.go" a LEGION_TEST_PG_DSN
# Both rules, in an internal and an external test file, and a second file naming a variable: one
# line.
importer "$root/packages/envoy/internal/m/m_test.go" m_test "$envoy_testdb"
naming "$root/packages/envoy/internal/m/internal_test.go" m DISPATCH_TEST_DATABASE_URL
naming "$root/packages/envoy/internal/m/more_test.go" m BROKER_TEST_DATABASE_URL
importer "$root/packages/daemon/internal/k/k_test.go" k "$daemon_testdb"
# A package under testdata, by both rules: go list ./... leaves it out.
importer "$root/packages/envoy/internal/m/testdata/fixture/fixture_test.go" fixture "$envoy_testdb"
naming "$root/packages/envoy/internal/m/testdata/fixture/named_test.go" fixture LEGION_TEST_PG_DSN
expected="packages/daemon/internal/k
packages/envoy/internal/Q
packages/envoy/internal/a
packages/envoy/internal/m
packages/envoy/internal/z"
users "$root" "$root/.github/scripts/database-users.sh"
check "exits 0" "$(is "$status" 0)"
check "prints each user once, sorted in the C locale, relative to the root, testdata left out" "$(is "$out" "$expected")"
check "the output is its own LC_ALL=C sort -u" "$(is "$out" "$(LC_ALL=C sort -u <<<"$out")")"
check "and no line names the root or starts with a slash" \
  "$(is "$(grep -c -e '^/' -e "$root" <<<"$out" || true)" 0)"
plain=$out
users "$root" "$root/.github/scripts/database-users.sh" --rule
check "--rule exits 0" "$(is "$status" 0)"
check "--rule names deps, name or both for each" "$(is "$out" "packages/daemon/internal/k	deps
packages/envoy/internal/Q	deps
packages/envoy/internal/a	name
packages/envoy/internal/m	both
packages/envoy/internal/z	deps")"
check "--rule lists the same directories" "$(is "$(cut -f1 <<<"$out")" "$plain")"
users "$root/packages/envoy/internal/a" ../../../../.github/scripts/database-users.sh
check "run from a subdirectory by a relative path, the same list" "$(is "$status:$out" "0:$expected")"
users "$work" "$root/.github/scripts/database-users.sh"
check "run from outside the tree, the same list" "$(is "$status:$out" "0:$expected")"
users "$root" "$root/.github/scripts/database-users.sh" --bogus
check "an unknown flag exits 2" "$(is "$status" 2)"
check "and prints nothing on standard output" "$(is "$out" "")"
check "saying what it takes" "$(contains "$(err)" 'takes no argument or --rule alone, got: --bogus')"
users "$root" "$root/.github/scripts/database-users.sh" --rule extra
check "a second argument exits 2" "$(is "$status" 2)"

echo "case U7: on this repository, every package of 6fe28d84 that still has Go files is listed"
check "the inventory is the 100 lines the plan derived" \
  "$(is "$(sha256sum "$inventory" | cut -d' ' -f1):$(wc -l <"$inventory" | tr -d ' ')" \
    "89c4b1bde10b93096a8dbf0aac9a8a707a084e7ddd9a44c91770da5abd852cc8:100")"
set +e
out=$(cd "$repo" && "$repo/.github/scripts/database-users.sh" 2>"$work/stderr")
status=$?
set -e
check "exits 0" "$(is "$status" 0)"
[ "$status" = 0 ] || err
missing=()
while IFS= read -r dir; do
  compgen -G "$repo/$dir/*.go" >/dev/null || continue
  [ "$(listed "$dir")" = true ] || missing+=("$dir")
done <"$inventory"
check "lists each line of the inventory whose directory still holds Go files (missing: ${missing[*]:-none})" \
  "$(is "${#missing[@]}" 0)"
check "packages/daemon/internal/blockers among them" "$(listed packages/daemon/internal/blockers)"
check "packages/envoy/internal/dispatch/api among them" "$(listed packages/envoy/internal/dispatch/api)"

echo "case U8: a module whose go list fails fails the run, named"
root=$(tree u8)
importer "$root/packages/envoy/internal/user/user_test.go" user "$envoy_testdb"
printf 'not a go.mod\n' >"$root/tools/go.mod"
users "$root" "$root/.github/scripts/database-users.sh"
check "a go.mod go cannot read exits 1" "$(is "$status" 1)"
check "and prints nothing on standard output" "$(is "$out" "")"
check "naming the module" \
  "$(contains "$(err)" '^database-users.sh: tools: go list -e -test -deps ./... failed (go.s errors are above)')"
check "after go's own error" "$(contains "$(err)" 'go.mod')"
root=$(tree u8-gone)
importer "$root/packages/envoy/internal/user/user_test.go" user "$envoy_testdb"
rm -r "$root/packages/envoy/infra"
users "$root" "$root/.github/scripts/database-users.sh"
check "a module directory that is gone exits 1" "$(is "$status" 1)"
check "and prints nothing on standard output" "$(is "$out" "")"
check "naming the module" "$(contains "$(err)" '^database-users.sh: packages/envoy/infra is no directory')"
root=$(tree u8-nomod)
importer "$root/packages/envoy/internal/user/user_test.go" user "$envoy_testdb"
rm "$root/packages/daemon/go.mod"
users "$root" "$root/.github/scripts/database-users.sh"
check "a module directory with no go.mod exits 1, rather than list it in the module above it" "$(is "$status" 1)"
check "naming the module" "$(contains "$(err)" '^database-users.sh: packages/daemon holds no go.mod')"

echo "case: a tree with no database user is refused: an empty list is no list"
root=$(tree empty)
users "$root" "$root/.github/scripts/database-users.sh"
check "exits 1" "$(is "$status" 1)"
check "and prints nothing on standard output" "$(is "$out" "")"
check "saying the list is empty" "$(contains "$(err)" 'an empty list is no list')"

summary "database-users.sh lists each package whose tests use a database, and refuses an incomplete list"
