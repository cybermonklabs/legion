#!/usr/bin/env bash
# Tests for `check-gh-version.sh`: the saved gh help names the gh the `gh` row of
# .github/ci-tools.yaml pins.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# script into it, so the script under test is the file CI runs.
#
# Run from anywhere: .github/scripts/check-gh-version.test.sh
# CI runs it as //.github/scripts:check_gh_version_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-gh-version.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# gh_row <version>: the gh row of a manifest at that version, beside a row of another tool.
gh_row() {
  printf 'registry: ghcr.io/example/ci\n\ntools:\n  - name: jj\n    version: 0.45.1\n  - name: gh\n    version: %s\n' "$1"
}

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/packages/daemon/cmd/legion/testdata/gh-help"
  ln -s "$check_script" "$root/.github/scripts/check-gh-version.sh"
  gh_row 2.107.0 > "$root/.github/ci-tools.yaml"
  echo "gh version 2.107.0 (2026-12-01)" > "$root/packages/daemon/cmd/legion/testdata/gh-help/VERSION"
  echo "$root"
}

run_check() {
  local root=$1
  set +e
  out=$("$root/.github/scripts/check-gh-version.sh" 2>&1)
  status=$?
  set -e
}

echo "case: the saved help is the gh row's"
root=$(fixture green)
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "says what it compared" "$(contains "$out" "the saved gh help is gh 2.107.0's, the gh row's")"

echo "case: the row moved and the help did not"
root=$(fixture moved)
gh_row 2.108.1 > "$root/.github/ci-tools.yaml"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names both and the fix" \
  "$(contains "$out" "saves gh 2.107.0's help, and .github/ci-tools.yaml's gh row pins gh 2.108.1: run packages/daemon/cmd/legion/testdata/regenerate-gh-help.sh with gh 2.108.1")"

echo "case: a row at no exact release"
root=$(fixture floating)
gh_row latest > "$root/.github/ci-tools.yaml"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$out" "gh row is at version 'latest', which is no exact gh release")"

echo "case: no gh row, or two"
root=$(fixture unpinned)
printf 'tools:\n  - name: jj\n    version: 0.45.1\n' > "$root/.github/ci-tools.yaml"
run_check "$root"
check "exits 1 with none" "$(is "$status" 1)"
check "says how many" "$(contains "$out" 'must hold one gh row; it holds 0')"
root=$(fixture twice)
printf '  - name: gh\n    version: 2.107.0\n' >> "$root/.github/ci-tools.yaml"
run_check "$root"
check "exits 1 with two" "$(is "$status" 1)"
check "says how many" "$(contains "$out" 'it holds 2')"

echo "case: a VERSION file that is no gh --version line, or none"
root=$(fixture garbled)
echo "2.107.0" > "$root/packages/daemon/cmd/legion/testdata/gh-help/VERSION"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$out" "holds '2.107.0', not the first line of \`gh --version\`")"
root=$(fixture missing)
rm "$root/packages/daemon/cmd/legion/testdata/gh-help/VERSION"
run_check "$root"
check "exits 1 when it is missing" "$(is "$status" 1)"
check "names it, without a traceback" "$(contains "$out" 'gh-help/VERSION is missing')"
check "no traceback" "$(is "$(contains "$out" 'Traceback')" false)"

summary "check-gh-version.sh"
