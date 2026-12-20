#!/usr/bin/env bash
# Tests for `check-fireevent-reasons.sh`: the real repository passes, over a count of calls it
# actually found.
#
# Run from anywhere: .github/scripts/check-fireevent-reasons.test.sh
# CI runs it as //.github/scripts:check_fireevent_reasons_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-fireevent-reasons.sh"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# The count matters as much as the exit status here: a script that resolved the wrong root would
# scan nothing, find nothing bare, and print the same cheerful line.
echo "case: the real repository passes, over calls it actually found"
set +e
out=$("$check_script" 2>&1)
status=$?
set -e
check "exits 0" "$(is "$status" 0)"
check "reports the clean scan" "$(contains "$out" 'carries a reason$')"
check "scanned a non-zero count of calls" "$(contains "$out" 'every one of the [1-9][0-9]* fireEvent calls')"

summary "check-fireevent-reasons.sh"
