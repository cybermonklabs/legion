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

# compared <job> <leg> <label> <result> <origin> <cached status> <fresh status> [<problem>...]: the
# comparator's comparison.json for the label, with the fields bazel-cache daily writes.
compared() {
  local job=$1 leg=$2 label=$3 result=$4 origin=$5 cached=$6 fresh=$7
  shift 7
  local path=${label#//}
  path=${path/://}
  local dir=$case/legs/bazel-bep-$job-$leg/daily/$job-$leg/$path
  mkdir -p "$dir"
  jq -n --arg suite "$job-$leg" --arg target "$label" --arg result "$result" --arg origin "$origin" \
    --arg cached "$cached" --arg fresh "$fresh" \
    '{suite: $suite, target: $target, cachedConfiguration: "c1", freshConfiguration: "c2", match: ($result == "same"),
      result: $result, cachedOrigin: $origin, cachedStatus: $cached, freshStatus: $fresh, problems: $ARGS.positional}' \
    --args "$@" > "$dir/comparison.json"
}

# report: runs the tool over the case, as run 4711, with a step summary; stdout in $out, stderr in
# $err, exit status in $status.
report() {
  status=0
  out=$(GITHUB_RUN_ID=4711 GITHUB_STEP_SUMMARY="$case/summary.md" bash "$tool" "$case/selection.json" "$case/legs" \
    "$case/out" 2> "$case/err") || status=$?
  err=$(< "$case/err")
}

# unblocked: $err without the stop-commands blocks' markers and the blank line before each
# (ci-log-guard.sh), so a check reads the script's own lines.
unblocked() { grep -Ev '^(::stop-commands::[0-9a-f]{32}|::[0-9a-f]{32}::|)$' <<<"$err" || true; }

# in_block <fixed string>: whether every line of $err that holds the string sits inside a
# stop-commands block, where the runner acts on no line, and at least one does.
in_block() {
  awk -v want="$1" '
    /^::stop-commands::[0-9a-f]+$/ { token = substr($0, 18); next }
    token != "" && $0 == "::" token "::" { token = ""; next }
    index($0, want) { found = 1; if (token == "") bare = 1 }
    END { print (found && !bare) ? "true" : "false" }' <<<"$err"
}

# counts: selected/compared/same_cached/same_executed/failed/differ/not_compared/unknown/external/withheld.
counts() {
  jq -r '.counts | "\(.selected)/\(.compared)/\(.same_cached)/\(.same_executed)/\(.failed)/\(.differ)/\(.not_compared)/\(.unknown)/\(.external)/\(.withheld)"' \
    "$case/out/report.json"
}

# A run's usual shape: arm64 leg 1 with two cacheable tests and one external, x86_64 leg 1 with one
# cacheable test, x86_64 leg 2 all external, and an empty browser leg whose job never ran.
USUAL='{"test-arm64": {"1": {"labels": ["//a:one_test", "//a:two_test", "//a:net_test"], "daily": ["//a:one_test", "//a:two_test"]}},
  "test-x86_64": {"1": {"labels": ["//x:x_test"], "daily": ["//x:x_test"]}, "2": {"labels": ["//x:live_test"], "daily": []}},
  "test-browser": {"1": {"labels": [], "daily": []}}}'

# usual_legs: every leg of USUAL read, the same, with the cache serving every ordinary result.
usual_legs() {
  leg_ran test-arm64 1 //a:one_test //a:two_test
  compared test-arm64 1 //a:one_test same cache PASSED PASSED
  compared test-arm64 1 //a:two_test same cache PASSED PASSED
  leg_ran test-x86_64 1 //x:x_test
  compared test-x86_64 1 //x:x_test same cache PASSED PASSED
  mkdir -p "$case/legs/bazel-bep-test-x86_64-2/daily"
  echo '{"comparison": "none owed"}' > "$case/legs/bazel-bep-test-x86_64-2/daily/empty"
}

# ---------------------------------------------------------------------------------- the same

new_case "every compared target the same, the cache serving each, passes"
selection "$USUAL"
usual_legs
report
check "exits 0" "$(is "$status" 0)"
check "counts 5 selected, 3 compared, 3 served, 0 executed, 0 failed, 0 differ, 2 external" "$(is "$(counts)" "5/3/3/0/0/0/0/0/2/0")"
check "says PASS" "$(is "$(jq -r .verdict "$case/out/report.json")" PASS)"
check "names the run" "$(is "$(jq -r '"\(.run_id) \(.head_sha) \(.route)"' "$case/out/report.json")" "4711 0123456789abcdef0123456789abcdef01234567 full")"
check "lists the external tests with their legs" \
  "$(is "$(jq -c '[.external[] | "\(.target) \(.leg)"]' "$case/out/report.json")" '["//a:net_test test-arm64 leg 1","//x:live_test test-x86_64 leg 2"]')"
check "writes report.md" "$(contains "$(cat "$case/out/report.md")" "^## Daily run with no cache: PASS")"
check "report.md says what a cached result checked means" "$(contains "$(cat "$case/out/report.md")" "the cache served the result with the cache: a cached result checked | 3")"
check "appends it to the step summary" "$(is "$(cat "$case/summary.md")" "$(cat "$case/out/report.md")")"
check "prints the counts" "$(contains "$out" "daily-report: PASS: 5 selected, 3 compared (3 the same with the cache serving")"
check "annotates nothing" "$(is "$(unblocked)" "")"

new_case "a withheld label is UNKNOWN by name, never a pass"
selection "$(jq -c '.["test-arm64"]["1"].labels += ["//a:smoke_test"] | .["test-arm64"]["1"].daily_withheld = {"//a:smoke_test": "reads ENVOY_SMOKE_IMAGE"}' <<< "$USUAL")"
usual_legs
report
check "exits 1" "$(is "$status" 1)"
check "counts it withheld and one UNKNOWN entry" "$(is "$(counts)" "6/3/3/0/0/0/0/1/2/1")"
check "names it with why" "$(contains "$err" "::error::daily comparison: UNKNOWN //a:smoke_test (test-arm64 leg 1): withheld from the daily set, so never compared: reads ENVOY_SMOKE_IMAGE")"
check "lists it apart from the external ones" \
  "$(is "$(jq -c '[.withheld[] | "\(.target) \(.leg)"]' "$case/out/report.json")" '["//a:smoke_test test-arm64 leg 1"]')"
check "says FAIL" "$(is "$(jq -r .verdict "$case/out/report.json")" FAIL)"

new_case "the same with both sides executed is listed apart, and the run passes while the cache served one"
selection "$USUAL"
usual_legs
compared test-arm64 1 //a:two_test same executed PASSED PASSED
compared test-x86_64 1 //x:x_test same mixed PASSED PASSED
report
check "exits 0" "$(is "$status" 0)"
check "counts 1 served and 2 executed" "$(is "$(counts)" "5/3/1/2/0/0/0/0/2/0")"
check "lists the executed ones by target" \
  "$(is "$(jq -c '[.executed[] | "\(.target) \(.origin)"]' "$case/out/report.json")" '["//a:two_test executed","//x:x_test mixed"]')"
check "report.md counts them apart" "$(contains "$(cat "$case/out/report.md")" "both sides executed: no cached result to check (listed below) | 2")"

new_case "a run where no compared result came from the cache is UNKNOWN"
selection "$USUAL"
usual_legs
compared test-arm64 1 //a:one_test same executed PASSED PASSED
compared test-arm64 1 //a:two_test same executed PASSED PASSED
compared test-x86_64 1 //x:x_test same executed PASSED PASSED
report
check "exits 1" "$(is "$status" 1)"
check "counts 3 executed and one UNKNOWN entry" "$(is "$(counts)" "5/3/0/3/0/0/0/1/2/0")"
check "says why" "$(contains "$err" "UNKNOWN the run: no compared target's result with the cache came from the cache (3 compared, every one executed on both sides)")"
check "says FAIL" "$(is "$(jq -r .verdict "$case/out/report.json")" FAIL)"

# ----------------------------------------------------------------------- differences, failures

new_case "a difference is named with its leg and fails"
selection "$USUAL"
usual_legs
compared test-arm64 1 //a:two_test differs cache PASSED FAILED \
  'summary (cached configuration c1, fresh configuration c2): cached "PASSED", fresh "FAILED"'
report
check "exits 1" "$(is "$status" 1)"
check "counts 1 differing, 3 compared" "$(is "$(counts)" "5/3/2/0/0/1/0/0/2/0")"
check "names it in report.json" "$(is "$(jq -r '.differ[] | "\(.target) \(.leg)"' "$case/out/report.json")" "//a:two_test test-arm64 leg 1")"
check "annotates it with the comparator's words" \
  "$(contains "$err" '::error::daily comparison: //a:two_test (test-arm64 leg 1) differs: summary (cached configuration c1, fresh configuration c2): cached "PASSED", fresh "FAILED"')"
check "report.md names it" "$(contains "$(cat "$case/out/report.md")" '^- `//a:two_test` (test-arm64 leg 1): summary')"

new_case "equal failures are failed on both sides, never the same"
selection "$USUAL"
usual_legs
compared test-arm64 1 //a:two_test same executed FAILED FAILED
report
check "exits 1" "$(is "$status" 1)"
check "counts 1 failed, not the same" "$(is "$(counts)" "5/3/2/0/1/0/0/0/2/0")"
check "names it with its statuses" "$(contains "$err" "::error::daily comparison: //a:two_test (test-arm64 leg 1) failed on both sides: FAILED with the cache, FAILED from nothing")"
check "report.md lists it apart" "$(contains "$(cat "$case/out/report.md")" "### Targets that failed on both sides")"
check "says FAIL" "$(is "$(jq -r .verdict "$case/out/report.json")" FAIL)"

new_case "a record whose result is unknown is UNKNOWN, not a difference"
selection "$USUAL"
usual_legs
compared test-x86_64 1 //x:x_test unknown executed PASSED "" "fresh: missing TestResult or TestSummary evidence"
report
check "exits 1" "$(is "$status" 1)"
check "counts it not compared, and no difference" "$(is "$(counts)" "5/2/2/0/0/0/1/1/2/0")"
check "names it" "$(contains "$err" "::error::daily comparison: UNKNOWN //x:x_test (test-x86_64 leg 1): fresh: missing TestResult or TestSummary evidence")"

new_case "a record with no result field is UNKNOWN"
selection "$USUAL"
usual_legs
jq 'del(.result)' "$case/legs/bazel-bep-test-x86_64-1/daily/test-x86_64-1/x/x_test/comparison.json" > "$case/edited.json"
mv "$case/edited.json" "$case/legs/bazel-bep-test-x86_64-1/daily/test-x86_64-1/x/x_test/comparison.json"
report
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "UNKNOWN //x:x_test (test-x86_64 leg 1): its comparison record has no result field")"

# ------------------------------------------------------------------------------- UNKNOWN

new_case "a leg's artifact missing is UNKNOWN for the leg"
selection "$USUAL"
usual_legs
rm -rf "$case/legs/bazel-bep-test-arm64-1"
report
check "exits 1" "$(is "$status" 1)"
check "counts its two targets not compared" "$(is "$(counts)" "5/1/1/0/0/0/2/1/2/0")"
check "names the leg once" "$(contains "$err" "::error::daily comparison: UNKNOWN test-arm64 leg 1: no evidence artifact bazel-bep-test-arm64-1, so its pair cannot be read (2 of its targets not compared)")"
check "and nothing more for it" "$(is "$(grep -c "test-arm64 leg 1" <<< "$err")" 1)"

new_case "a leg with an empty daily set and no record is UNKNOWN"
selection "$USUAL"
usual_legs
rm "$case/legs/bazel-bep-test-x86_64-2/daily/empty"
report
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "UNKNOWN test-x86_64 leg 2: its daily set is empty, and the daily step left no record of that")"

new_case "a daily step that never ran is UNKNOWN"
selection "$USUAL"
usual_legs
rm "$case/legs/bazel-bep-test-x86_64-1/daily/set.txt"
report
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "UNKNOWN test-x86_64 leg 1: the daily step left neither daily/empty nor daily/set.txt, so it never ran")"
check "its target is not counted compared, though a record is there" "$(is "$(counts)" "5/2/2/0/0/0/1/1/2/0")"

new_case "daily/empty beside a daily set is UNKNOWN"
selection "$USUAL"
usual_legs
echo '{}' > "$case/legs/bazel-bep-test-x86_64-1/daily/empty"
report
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "UNKNOWN test-x86_64 leg 1: the daily step recorded no comparison owed (daily/empty), and the daily set holds 1 target(s)")"

new_case "a set.txt other than the selection's daily set is UNKNOWN"
selection "$USUAL"
usual_legs
printf '//a:one_test\n' > "$case/legs/bazel-bep-test-arm64-1/daily/set.txt"
report
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "UNKNOWN test-arm64 leg 1: daily/set.txt is not the daily set of the selection")"

new_case "a label with no comparison record is UNKNOWN by name"
selection "$USUAL"
usual_legs
rm "$case/legs/bazel-bep-test-arm64-1/daily/test-arm64-1/a/two_test/comparison.json"
report
check "exits 1" "$(is "$status" 1)"
check "names the target" "$(contains "$err" "UNKNOWN //a:two_test (test-arm64 leg 1): no comparison record")"
check "the other target of the leg still compared" "$(is "$(counts)" "5/2/2/0/0/0/1/1/2/0")"

new_case "a comparison record that is not JSON is UNKNOWN"
selection "$USUAL"
usual_legs
printf '{not json' > "$case/legs/bazel-bep-test-x86_64-1/daily/test-x86_64-1/x/x_test/comparison.json"
report
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "UNKNOWN test-x86_64 leg 1: a comparison record under daily/test-x86_64-1 is not JSON")"

new_case "a run from nothing a cache served is UNKNOWN, and its targets that do not differ are not compared"
selection "$USUAL"
usual_legs
echo "4 action(s) from a remote cache hit" > "$case/legs/bazel-bep-test-arm64-1/fresh/cache-hits.txt"
report
check "exits 1" "$(is "$status" 1)"
check "names the cache" "$(contains "$err" "UNKNOWN test-arm64 leg 1: the run from nothing is no run from nothing: 4 action(s) from a remote cache hit (2 of its targets not compared)")"
check "counts its two targets not compared" "$(is "$(counts)" "5/1/1/0/0/0/2/1/2/0")"
# A difference in such a leg is still two results that disagree.
compared test-arm64 1 //a:one_test differs cache PASSED FAILED 'summary (cached configuration c1, fresh configuration c2): cached "PASSED", fresh "FAILED"'
report
check "a difference there stays a difference" "$(is "$(counts)" "5/2/1/0/0/1/1/1/2/0")"

new_case "no cache-hit record is UNKNOWN"
selection "$USUAL"
usual_legs
rm "$case/legs/bazel-bep-test-x86_64-1/fresh/cache-hits.txt"
report
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$err" "UNKNOWN test-x86_64 leg 1: no record of the caches that served the run from nothing (fresh/cache-hits.txt)")"

new_case "a selection missing, incomplete or of another run is UNKNOWN"
report
check "missing: exits 1" "$(is "$status" 1)"
check "missing: names it" "$(contains "$err" "UNKNOWN the run: no selection manifest at $case/selection.json")"
check "missing: no second entry for comparing nothing" "$(is "$(jq '.unknown | length' "$case/out/report.json")" 1)"
selection "$USUAL"
usual_legs
jq '.complete = false' "$case/selection.json" > "$case/edited.json"
mv "$case/edited.json" "$case/selection.json"
report
check "incomplete: exits 1" "$(is "$status" 1)"
check "incomplete: names it" "$(contains "$err" "is not a complete selection")"
selection "$USUAL"
jq '.run_id = "99"' "$case/selection.json" > "$case/edited.json"
mv "$case/edited.json" "$case/selection.json"
report
check "another run: exits 1" "$(is "$status" 1)"
check "another run: names both" "$(contains "$err" "the selection manifest is run 99's, and this is run 4711")"

# --------------------------------------------------------------------------- nothing compared

new_case "a run that compared nothing is UNKNOWN, never a pass"
selection '{"test-arm64": {"1": {"labels": [], "daily": []}}, "test-x86_64": {"1": {"labels": ["//x:live_test"], "daily": []}}}'
mkdir -p "$case/legs/bazel-bep-test-x86_64-1/daily"
echo '{}' > "$case/legs/bazel-bep-test-x86_64-1/daily/empty"
report
check "exits 1" "$(is "$status" 1)"
check "counts nothing compared" "$(is "$(counts)" "1/0/0/0/0/0/0/1/1/0")"
check "says why" "$(contains "$err" "UNKNOWN the run: it compared no target")"
check "says FAIL" "$(is "$(jq -r .verdict "$case/out/report.json")" FAIL)"
# The control: the same run with one cacheable test the cache served passes.
selection '{"test-arm64": {"1": {"labels": ["//a:one_test"], "daily": ["//a:one_test"]}}, "test-x86_64": {"1": {"labels": ["//x:live_test"], "daily": []}}}'
leg_ran test-arm64 1 //a:one_test
compared test-arm64 1 //a:one_test same cache PASSED PASSED
report
check "the control passes" "$(is "$status" 0)"

new_case "a selection of empty legs alone compared nothing"
selection '{"test-arm64": {"1": {"labels": [], "daily": []}}}'
report
check "exits 1" "$(is "$status" 1)"
check "says why" "$(contains "$err" "UNKNOWN the run: it compared no target")"

# ---------------------------------------------------------------- downloaded text in the log

new_case "a line feed in the downloaded selection's run id stays inside the ::error:: line"
selection "$USUAL"
jq '.run_id = "99\n::warning::planted-lf"' "$case/selection.json" > "$case/edited.json"
mv "$case/edited.json" "$case/selection.json"
report
check "exits 1" "$(is "$status" 1)"
check "names the run on one line" \
  "$(contains "$err" "^::error::daily comparison: UNKNOWN the run: the selection manifest is run 99 ::warning::planted-lf's, and this is run 4711$")"
check "starts no line of its own" "$(is "$(contains "$err" '^::warning::')" false)"

new_case "a job of the downloaded selection that is no object of legs: jq's words stay in a block"
selection '{"test-arm64": "##[error]planted"}'
report
check "exits 1" "$(is "$status" 1)"
check "jq's words, which quote the job, are inside a block" "$(in_block '##[error]p')"
check "names it" "$(contains "$err" "UNKNOWN the run: the selection manifest's legs could not be read")"

new_case "a downloaded comparison record whose problems are no list: jq's words stay in a block"
selection "$USUAL"
usual_legs
compared test-arm64 1 //a:two_test differs cache PASSED FAILED
record=$case/legs/bazel-bep-test-arm64-1/daily/test-arm64-1/a/two_test/comparison.json
jq '.problems = "##[error]planted"' "$record" > "$case/edited.json"
mv "$case/edited.json" "$record"
report
check "fails" "$(is "$(test "$status" -ne 0 && echo yes)" yes)"
check "jq's words, which quote the problems, are inside a block" "$(in_block '##[error]p')"

new_case "a jq that fails part way through the ::error:: lines: each line it made is printed"
# The jq here makes the first ::error:: line and then fails, as one that meets a value it cannot
# read part way would: that line still acts, and jq's words, which quote the report, stay in a
# block. Every other jq the tool runs is the real one.
selection "$USUAL"
usual_legs
compared test-arm64 1 //a:one_test differs cache PASSED FAILED 'first problem'
compared test-arm64 1 //a:two_test differs cache PASSED FAILED 'second problem'
mkdir -p "$work/partial-jq"
cat > "$work/partial-jq/jq" <<SH
#!/usr/bin/env bash
case "\$*" in
  *'def one:'*)
    "$(command -v jq)" "\$@" | head -n 1
    echo 'jq: error (at report.json:0): ##[error]planted' >&2
    exit 5 ;;
esac
exec "$(command -v jq)" "\$@"
SH
chmod 0755 "$work/partial-jq/jq"
PATH="$work/partial-jq:$PATH" report
check "exits with jq's status" "$(is "$status" 5)"
check "the line jq made before it failed is the step's own command" \
  "$(contains "$(unblocked)" '^::error::daily comparison: //a:one_test (test-arm64 leg 1) differs: first problem$')"
check "jq's words, which quote the report, are inside a block" "$(in_block '##[error]planted')"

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

# ------------------------------------------------------------------------------------- usage

new_case "a usage it does not know exits 2"
status=0
bash "$tool" "$case/selection.json" 2> "$case/err" || status=$?
check "exits 2" "$(is "$status" 2)"
check "names the usage" "$(contains "$(cat "$case/err")" "usage: daily-report.sh <selection.json>")"

summary "daily-report.sh reads every leg's pair and names each target whose result from nothing differs from the cached one"
