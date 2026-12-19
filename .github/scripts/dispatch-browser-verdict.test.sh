#!/usr/bin/env bash
# Tests for `dispatch-browser-verdict.sh`'s reading of the merged report's count of failed rows:
# a count of no failed row passes, a count it can hold fails the job and names it, and a count
# with more digits than bash's integers hold fails the job too, where bash's own test would error
# and the job would pass.
#
# Run from anywhere: .github/scripts/dispatch-browser-verdict.test.sh
# CI runs it as //.github/scripts:dispatch_browser_verdict_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
verdict_script="$script_dir/dispatch-browser-verdict.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# verdict <stats.unexpected, as JSON>: runs the script over a merged report that holds that count,
# every job a success; sets status and err.
verdict() {
  local temp
  temp=$(mktemp -d "$work/runner.XXXXXX")
  printf '{"stats": {"unexpected": %s}}\n' "$1" >"$temp/report.json"
  status=0
  RUNNER_TEMP=$temp bash "$verdict_script" success success success success success success \
    2>"$temp/err" || status=$?
  err=$(<"$temp/err")
}

echo "case: no failed row passes"
verdict 0
check "exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$err" "")"

echo "case: a count of 18 digits fails the job and names the count"
verdict 999999999999999999
check "exits 1" "$(is "$status" 1)"
check "names the count" \
  "$(is "$err" "::error::the merged report holds 999999999999999999 failed rows; reading three above says which legs they came from")"

echo "case: a count of 20 digits, past what bash's integers hold, fails the job"
verdict 99999999999999999999
check "exits 1" "$(is "$status" 1)"
check "says the count cannot be counted, and bash's test raised no error of its own" \
  "$(is "$err" "::error::the merged report's stats.unexpected is no whole number of at most 18 digits, so its failed rows cannot be counted")"

summary "dispatch-browser-verdict.sh"
