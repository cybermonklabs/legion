#!/usr/bin/env bash
# Tests for `check-gh-version.sh`: the saved gh help names the gh the gh row of
# .github/ci-tools.yaml pins, which the worker image ships.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# script into it, so the script under test is the file CI runs.
#
# Run from anywhere: .github/scripts/check-gh-version.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-gh-version.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# colon is the colon of a path:line that the check under test prints. It is built at run
# time so that this file's text holds no path followed by a colon and a line number, which
# ci_citations.py refuses wherever it stands under .github.
colon=':'

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/packages/daemon/cmd/legion/testdata/gh-help"
  ln -s "$check_script" "$root/.github/scripts/check-gh-version.sh"
  printf 'tools:\n  - name: jj\n    version: 0.45.1\npins:\n  - name: gh\n    version: 2.98.0\n' \
    > "$root/.github/ci-tools.yaml"
  echo "gh version 2.98.0 (2026-08-20)" > "$root/packages/daemon/cmd/legion/testdata/gh-help/VERSION"
  echo "$root"
}

run_check() {
  local root=$1
  set +e
  out=$("$root/.github/scripts/check-gh-version.sh" 2>&1)
  status=$?
  set -e
}

echo "case: the saved help is the pinned gh's"
root=$(fixture green)
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "says what it compared" "$(contains "$out" "the saved gh help is gh 2.98.0's, the worker image's pin")"

echo "case: the pin moved and the help did not"
root=$(fixture moved)
sed -i 's/version: 2.98.0/version: 2.99.1/' "$root/.github/ci-tools.yaml"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names both and the fix" \
  "$(contains "$out" "saves gh 2.98.0's help, and the gh row at .github/ci-tools.yaml${colon}5 pins gh 2.99.1: run packages/daemon/cmd/legion/testdata/regenerate-gh-help.sh with gh 2.99.1")"

echo "case: a pin that is no exact release"
root=$(fixture floating)
sed -i 's/version: 2.98.0/version: latest/' "$root/.github/ci-tools.yaml"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$out" "the gh row's version is 'latest', no exact gh release")"

echo "case: no gh row, or two"
root=$(fixture unpinned)
sed -i 's/name: gh$/name: gh-old/' "$root/.github/ci-tools.yaml"
run_check "$root"
check "exits 1 with none" "$(is "$status" 1)"
check "says how many" "$(contains "$out" 'must hold one gh row under pins:, whose version is the gh the worker image ships; it holds 0')"
root=$(fixture twice)
printf '  - name: gh\n    version: 2.98.0\n' >> "$root/.github/ci-tools.yaml"
run_check "$root"
check "exits 1 with two" "$(is "$status" 1)"
check "says how many" "$(contains "$out" 'it holds 2')"
root=$(fixture tools-row)
printf 'tools:\n  - name: gh\n    version: 2.98.0\n' > "$root/.github/ci-tools.yaml"
run_check "$root"
check "exits 1 for a gh row under tools: alone" "$(is "$status" 1)"
check "says where the row is read" "$(contains "$out" 'one gh row under pins:')"

echo "case: a VERSION file that is no gh --version line, or none"
root=$(fixture garbled)
echo "2.98.0" > "$root/packages/daemon/cmd/legion/testdata/gh-help/VERSION"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$out" "holds '2.98.0', not the first line of \`gh --version\`")"
root=$(fixture missing)
rm "$root/packages/daemon/cmd/legion/testdata/gh-help/VERSION"
run_check "$root"
check "exits 1 when it is missing" "$(is "$status" 1)"
check "names it, without a traceback" "$(contains "$out" 'gh-help/VERSION is missing')"
check "no traceback" "$(is "$(contains "$out" 'Traceback')" false)"

summary "check-gh-version.sh"
