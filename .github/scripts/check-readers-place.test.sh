#!/usr/bin/env bash
# Tests for `check-readers-place.sh`: the real repository passes, over a count of sites it
# actually found.
#
# Run from anywhere: .github/scripts/check-readers-place.test.sh
# CI runs it as //.github/scripts:check_readers_place_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-readers-place.sh"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# The count matters as much as the exit status here: a script that resolved the wrong root would
# scan nothing, find nothing bare, and print the same cheerful line.
echo "case: the real repository passes, over sites it actually found"
set +e
out=$("$check_script" 2>&1)
status=$?
set -e
check "exits 0" "$(is "$status" 0)"
check "reports the clean scan" "$(contains "$out" 'carries a reason')"
check "scanned a non-zero count of sites" "$(contains "$out" 'every one of the [1-9][0-9]* scroll sites')"
check "says how much it read" "$(contains "$out" '[1-9][0-9]* files under packages/dispatch/web/src, packages/proof-editor/src')"

summary "check-readers-place.sh"
