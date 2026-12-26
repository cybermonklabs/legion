#!/usr/bin/env bash
# Tests for `shellcheck-tree.sh`: which results it reads (git's shell class, not every result), and
# each way it fails: an error ShellCheck reported, another exit, a result with no exit line, a
# shell-class path with no result, and a class that lists no path. Each case writes a scratch tree
# of results, a paths file and an attributes file, and runs the real script over them; no
# ShellCheck runs.
#
# Run from anywhere: .github/scripts/shellcheck-tree.test.sh
# CI runs it as //.github/scripts:shellcheck_tree_test, in a test leg of ci.yaml.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
checker="$script_dir/shellcheck-tree.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture: a tree of four paths, of which a.sh and d/b.sh are of the shell class; the fixture
# under testdata/ is a .sh of the test-data class, whose result holds an error that must go unread.
fixture() {
  rm -rf "$work/case"
  mkdir -p "$work/case/results/d/testdata"
  printf '%s\n' '*.sh quality-class=shell' '**/testdata/** quality-class=test-data' '*.md quality-class=markdown' > "$work/case/attributes"
  printf '%s\n' a.sh d/b.sh d/testdata/c.sh README.md > "$work/case/paths"
  echo "exit 0" > "$work/case/results/a.sh"
  echo "exit 0" > "$work/case/results/d/b.sh"
  printf '%s\n' "d/testdata/c.sh:1:1: error: planted [SC1000]" "exit 1" > "$work/case/results/d/testdata/c.sh"
}

run() {
  set +e
  out=$("$checker" "$work/case/results" "$work/case/paths" "$work/case/attributes" 2>&1)
  rc=$?
  set -e
}

echo "case: every shell-class file is clean; a test-data file's error is not read"
fixture
run
check "exits 0" "$(is "$rc" 0)"
check "reads the two shell-class files" "$(contains "$out" '^ShellCheck read 2 shell-class files: 0 failed, 0 unread$')"
check "prints no line of the test-data file" "$(is "$(contains "$out" 'planted')" false)"

echo "case: ShellCheck reported an error"
fixture
printf '%s\n' "d/b.sh:3:5: error: Couldn't parse this function. [SC1073]" "exit 1" > "$work/case/results/d/b.sh"
run
check "exits 1" "$(is "$rc" 1)"
check "prints ShellCheck's line" "$(contains "$out" '^d/b.sh:3:5: error: Couldn.t parse this function. \[SC1073\]$')"
check "adds no ::error line for an error ShellCheck named" "$(is "$(contains "$out" '::error')" false)"
check "counts it" "$(contains "$out" '^ShellCheck read 2 shell-class files: 1 failed, 0 unread$')"

echo "case: ShellCheck ran out of memory on a file whose name GitHub's property escapes"
fixture
printf '%s\n' a.sh 'o:m,%.sh' d/b.sh > "$work/case/paths"
echo "exit 251" > "$work/case/results/o:m,%.sh"
run
check "exits 1" "$(is "$rc" 1)"
check "names the file and its exit" "$(contains "$out" '^::error file=o%3Am%2C%25.sh::ShellCheck exited 251 on this file$')"

echo "case: a result with no exit line"
fixture
: > "$work/case/results/a.sh"
run
check "exits 1" "$(is "$rc" 1)"
check "names the file" "$(contains "$out" "^::error file=a.sh::its ShellCheck result ends in '', not in exit <status>$")"

echo "case: a shell-class path with no result"
fixture
rm "$work/case/results/a.sh"
run
check "exits 1" "$(is "$rc" 1)"
check "names the path and the selector to widen" "$(contains "$out" '^::error file=.github/scripts/families/tree_checks.bzl::these shell-class paths have no ShellCheck result.*: a.sh$')"
check "counts it" "$(contains "$out" '^ShellCheck read 1 shell-class files: 0 failed, 1 unread$')"

echo "case: the class lists no path"
fixture
echo '*.sh quality-class=text' > "$work/case/attributes"
run
check "exits 2" "$(is "$rc" 2)"
check "says it read nothing" "$(contains "$out" 'UNKNOWN: the shell class lists no path of the tree')"

echo "case: no paths file"
fixture
: > "$work/case/paths"
run
check "exits 2" "$(is "$rc" 2)"
check "says the tree has no path" "$(contains "$out" 'lists no path of the tree')"

echo "case: a wrong argument count"
set +e
out=$("$checker" "$work/case/results" 2>&1)
rc=$?
set -e
check "exits 2" "$(is "$rc" 2)"
check "prints the usage" "$(contains "$out" '^usage: shellcheck-tree.sh')"

summary "shellcheck-tree.sh"
