#!/usr/bin/env bash
# Tests for .github/scripts/daily-report.sh. DAILY_REPORT_TEST_BAZEL_CACHE, where set, names the
# built //tools/bazelci/cmd/bazel-cache, for the cases that run the real comparator.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tool="$script_dir/daily-report.sh"
shapes="$script_dir/../../tools/bazelci/testdata/bazel"
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT

# new_case <what it tests>: a fresh case directory, $case, with its legs directory.
new_case() {
  echo "case: $1"
  case=$(mktemp -d "$work/case.XXXXXX")
  mkdir -p "$case/legs"
}

# selection <legs JSON>: the case's selection.json of run 4711, each leg {labels, daily[, daily_withheld]}.
selection() {
  jq -n --argjson legs "$1" '{run_id: "4711", run_attempt: "1", head_sha: "0123456789abcdef0123456789abcdef01234567",
    route: "full", complete: true, legs: $legs}' > "$case/selection.json"
}

# leg_ran <job> <leg> <label>...: the leg's artifact after a daily step that ran the labels from
# nothing with no cache serving it: daily/set.txt and an empty cache-hit record.
leg_ran() {
  local job=$1 leg=$2
  shift 2
  local dir=$case/legs/bazel-bep-$job-$leg
  mkdir -p "$dir/daily" "$dir/fresh"
  printf '%s\n' "$@" > "$dir/daily/set.txt"
  : > "$dir/fresh/cache-hits.txt"
}

# report: runs the tool over the case, as run 4711, with a step summary; stdout in $out, stderr in
# $err, exit status in $status.
report() {
  status=0
  out=$(GITHUB_RUN_ID=4711 GITHUB_STEP_SUMMARY="$case/summary.md" bash "$tool" "$case/selection.json" "$case/legs" \
    "$case/out" 2> "$case/err") || status=$?
  err=$(< "$case/err")
}

# counts: selected/compared/same_cached/same_executed/failed/differ/not_compared/unknown/external/withheld.
counts() {
  jq -r '.counts | "\(.selected)/\(.compared)/\(.same_cached)/\(.same_executed)/\(.failed)/\(.differ)/\(.not_compared)/\(.unknown)/\(.external)/\(.withheld)"' \
    "$case/out/report.json"
}

# ------------------------------------------------------------------------- the real comparator

# real <cached BEP> <fresh BEP> <label>: one leg of arm64 over the label, compared by the real
# comparator, then the report; the comparator's status in $comparison.
real() {
  selection "{\"test-arm64\": {\"1\": {\"labels\": [\"$3\"], \"daily\": [\"$3\"]}}}"
  leg_ran test-arm64 1 "$3"
  comparison=0
  "$comparator" daily --cached-bep "$1" --fresh-bep "$2" --suite test-arm64-1 --target "$3" \
    --artifacts "$case/legs/bazel-bep-test-arm64-1/daily" > "$case/comparison.txt" || comparison=$?
  report
}

if [ -n "${DAILY_REPORT_TEST_BAZEL_CACHE:-}" ]; then
  case $DAILY_REPORT_TEST_BAZEL_CACHE in
    /*) comparator=$DAILY_REPORT_TEST_BAZEL_CACHE ;;
    *) comparator="$script_dir/../../$DAILY_REPORT_TEST_BAZEL_CACHE" ;;
  esac
  [ -x "$comparator" ] || { echo "daily-report.test.sh: DAILY_REPORT_TEST_BAZEL_CACHE names no program: $comparator" >&2; exit 1; }
  # A captured invocation that tested //:pass_test alone and executed it; the same with its result
  # marked as the remote cache serves one (executionInfo.cachedRemotely); and the same executed in
  # another invocation.
  pass="$shapes/../uploads/build/results/bep.json"
  jq -c 'if .id.testResult then .testResult.executionInfo.cachedRemotely = true else . end' "$pass" > "$work/served.json"
  sed 's#c5098dee-30d6-4a63-8832-e767510a7024#c5098dee-30d6-4a63-8832-e767510a7025#' "$pass" > "$work/again.json"
  new_case "the real comparator: a result the cache served, the same from nothing"
  real "$work/served.json" "$work/again.json" //:pass_test
  check "the comparator found them the same" "$(is "$comparison" 0)"
  check "the report counts it the same with the cache serving" "$(is "$(counts)" "1/1/1/0/0/0/0/0/0/0")"
  check "and passes" "$(is "$status" 0)"
  new_case "the real comparator: a result the cache served, failed from nothing"
  # The failure shape, its //:fail_test renamed //:pass_test, FAILED, as a run from nothing executed it.
  sed 's#//:fail_test#//:pass_test#g' "$shapes/failure/bep.json" > "$case/fresh.json"
  real "$work/served.json" "$case/fresh.json" //:pass_test
  check "the comparator found a difference" "$(is "$comparison" 1)"
  check "the report names it as a difference" "$(is "$(jq -r '.differ[].target' "$case/out/report.json")" //:pass_test)"
  check "with the comparator's summary problem" "$(contains "$err" '//:pass_test (test-arm64 leg 1) differs: summary .*cached "PASSED", fresh "FAILED"')"
  new_case "the real comparator: two executions that agree are no cached result checked"
  real "$pass" "$work/served.json" //:pass_test
  check "the comparator rejects a fresh side the cache served" "$(is "$comparison" 1)"
  check "the report reads that as UNKNOWN, not a difference" "$(is "$(counts)" "1/0/0/0/0/0/1/2/0/0")"
  real "$pass" "$work/again.json" //:pass_test
  check "two executions: the comparator calls them the same" "$(is "$comparison" 0)"
  check "two executions: the report counts them executed, not served" "$(is "$(counts)" "1/1/0/1/0/0/0/1/0/0")"
  check "two executions: so the run checked no cached result" "$(contains "$err" "no compared target's result with the cache came from the cache")"
  new_case "the real comparator: two equal failures"
  sed 's#3103b1be-8276-42cb-86b6-2d99a183c11b#3103b1be-8276-42cb-86b6-2d99a183c11c#' "$shapes/failure/bep.json" > "$case/second.json"
  real "$shapes/failure/bep.json" "$case/second.json" //:fail_test
  check "the comparator found them the same" "$(is "$comparison" 0)"
  check "the report counts them failed on both sides" "$(is "$(counts)" "1/1/0/0/1/0/0/1/0/0")"
  check "and fails" "$(is "$status" 1)"
else
  echo "case: the real comparator: skipped, DAILY_REPORT_TEST_BAZEL_CACHE names no built bazel-cache"
fi

summary "daily-report.sh reads every leg's pair and names each target whose result from nothing differs from the cached one"
