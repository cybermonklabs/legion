#!/usr/bin/env bash
# Tests for .github/scripts/leg-evidence.sh, the evidence a test leg keeps beside a run's BEP: each
# result's provenance in test-results.jsonl, each target's testlogs directory found by the test.log
# (a wrapper's among them, a reused result's and an unlisted shell harness's not), the ordinary
# run's spec report, report.jsonl, which holds the events of each such result, executed or reused,
# and each go test report in a result's test outputs (a formal model's, forced-order.sh's), and
# none of a fresh run, a leg with no such list, a run that left no BEP, a cut-off BEP, a directory
# that is gone or a URI that is no file path, and a usage it does not know.
#
# The fixture BEPs are Bazel's own, captured with --nobuild_event_json_file_path_conversion
# (tools/bazelci/testdata/bazel/<shape>/command.txt): cold, three targets that ran (one of an
# external repository, one with test outputs), and flaky, a test whose first attempt failed and
# whose second passed. Each is staged as the Go tests of tools/bazelci/bep stage it: its testlogs
# copied under $TMPDIR (mktemp -d honours it) and every URI into the captured testlogs directory
# pointed at the copy.
#
# Run from anywhere: .github/scripts/leg-evidence.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tool="$script_dir/leg-evidence.sh"
shapes="$script_dir/../../tools/bazelci/testdata/bazel"
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT

# stage <shape> <runner temp> <run> [<jq edit>]: the shape's BEP as <runner temp>/leg/<run>/bep.json,
# its URIs pointed at a copy of its testlogs under <runner temp>/bazel-out/k8-fastbuild/testlogs.
stage() {
  local shape=$1 temp=$2 run=$3 edit=${4:-.}
  local testlogs="$temp/bazel-out/k8-fastbuild/testlogs"
  mkdir -p "$testlogs" "$temp/leg/$run"
  cp -R "$shapes/$shape/testlogs/." "$testlogs/"
  local uri root data
  uri=$(jq -r -n 'first(inputs | select(.id.testResult) | .testResult.testActionOutput[] | select(.name == "test.log") | .uri)' "$shapes/$shape/bep.json")
  root=${uri%%/testlogs/*}/testlogs/
  data=$(< "$shapes/$shape/bep.json")
  printf '%s\n' "${data//"$root"/"file://$testlogs/"}" | jq -c "$edit" > "$temp/leg/$run/bep.json"
}

# run_tool <runner temp> <argument>...: runs the script, its stdout in $out, stderr in $err, exit
# status in $status.
run_tool() {
  local temp=$1
  shift
  status=0
  out=$(RUNNER_TEMP="$temp" bash "$tool" "$@" 2> "$work/err") || status=$?
  err=$(< "$work/err")
}

# size_of <file>: its size in bytes, or `none` where there is no such file.
size_of() {
  if [ -f "$1" ]; then wc -c < "$1" | tr -d ' '; else echo none; fi
}

echo "case: a retried test's results and its whole testlogs directory are kept"
temp="$work/flaky"
stage flaky "$temp" ordinary
run_tool "$temp" test-arm64 1 ordinary
kept="$temp/leg/ordinary"
check "exits 0" "$(is "$status" 0)"
check "one line per attempt" "$(is "$(wc -l < "$kept/test-results.jsonl" | tr -d ' ')" 2)"
check "the failed attempt is FAILED and executed" \
  "$(is "$(jq -c 'select(.id.attempt == 1) | [.id["label"], .status, .execution]' "$kept/test-results.jsonl")" '["//:flaky_test","FAILED","executed"]')"
check "the passing attempt is PASSED and executed" \
  "$(is "$(jq -c 'select(.id.attempt == 2) | [.id["label"], .status, .execution]' "$kept/test-results.jsonl")" '["//:flaky_test","PASSED","executed"]')"
for file in test.log test.xml test.outputs/try.txt test_attempts/attempt_1.log test_attempts/attempt_1.xml; do
  check "keeps $file as Bazel wrote it" \
    "$(cmp -s "$shapes/flaky/testlogs/flaky_test/$file" "$kept/testlogs/flaky_test/$file" && echo true || echo false)"
done
check "says what it kept" "$(contains "$out" "kept 2 ordinary test result(s)")"

echo "case: the fresh run's evidence goes to its own directory, an external repository's under external/"
temp="$work/cold"
stage cold "$temp" fresh
run_tool "$temp" test-arm64 2 fresh
kept="$temp/leg/fresh"
check "exits 0" "$(is "$status" 0)"
check "three results" "$(is "$(wc -l < "$kept/test-results.jsonl" | tr -d ' ')" 3)"
check "an external repository's target keeps its path" "$(is "$(cat "$kept/testlogs/external/ext+/ext_test/test.log")" "$(cat "$shapes/cold/testlogs/external/ext+/ext_test/test.log")")"
check "a target's test outputs are kept unzipped" \
  "$(cmp -s "$shapes/cold/testlogs/reports_test/test.outputs/screens/note.txt" "$kept/testlogs/reports_test/test.outputs/screens/note.txt" && echo true || echo false)"
check "nothing is written for the ordinary run" "$(is "$(ls "$temp/leg")" fresh)"

echo "case: a result the cache served says which cache"
temp="$work/cached"
stage cold "$temp" ordinary '
  if .id.testResult["label"] == "//:pass_test" then .testResult.cachedLocally = true
  elif .id.testResult["label"] == "//:reports_test" then .testResult.executionInfo.cachedRemotely = true
  else . end'
run_tool "$temp" test-x86_64 1 ordinary
results="$temp/leg/ordinary/test-results.jsonl"
check "exits 0" "$(is "$status" 0)"
check "a local hit is reused-local" "$(is "$(jq -r 'select(.id["label"] == "//:pass_test") | .execution' "$results")" reused-local)"
check "a remote hit is reused-remote" "$(is "$(jq -r 'select(.id["label"] == "//:reports_test") | .execution' "$results")" reused-remote)"
check "a run is executed" "$(is "$(jq -r 'select(.id["label"] == "@@ext+//:ext_test") | .execution' "$results")" executed)"

echo "case: a directory that is gone and a URI that is no file path are named and left out"
temp="$work/gone"
stage cold "$temp" ordinary '
  if .id.testResult["label"] == "//:reports_test" then .testResult.testActionOutput |= map(if .name == "test.log" then .uri = "bytestream://cache/blobs/0/1" else . end) else . end'
rm -rf "$temp/bazel-out/k8-fastbuild/testlogs/pass_test"
run_tool "$temp" test-browser 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "names the directory that is gone" "$(contains "$err" "pass_test is not on this runner; not copied")"
check "names the URI that is no file path" "$(contains "$err" "bytestream://cache/blobs/0/1 is no file:// path; not copied")"
check "still keeps the other target" "$(is "$(ls "$temp/leg/ordinary/testlogs/external/ext+/ext_test" | grep -c '^test.log$')" 1)"
check "still lists every result" "$(is "$(wc -l < "$temp/leg/ordinary/test-results.jsonl" | tr -d ' ')" 3)"

echo "case: a BEP cut off inside its last event keeps the events before it"
temp="$work/cut"
stage flaky "$temp" ordinary
bep="$temp/leg/ordinary/bep.json"
last=$(grep -m 1 -n '^{"id":{"testSummary"' "$bep" | cut -d: -f1)
{ head -n "$((last - 1))" "$bep"; sed -n "${last}p" "$bep" | cut -c 1-80; } > "$work/cut.json"
mv "$work/cut.json" "$bep"
run_tool "$temp" test-arm64 3 ordinary
check "exits 0" "$(is "$status" 0)"
check "keeps both attempts written before the cut" "$(is "$(wc -l < "$temp/leg/ordinary/test-results.jsonl" | tr -d ' ')" 2)"
check "still copies the directory" "$(is "$(test -f "$temp/leg/ordinary/testlogs/flaky_test/test.log" && echo yes)" yes)"

# The Go cases run a copy of the script in a scratch checkout that holds a Go module, pkg/
# (example.com/m/pkg), since the script finds a package's module from its own place, and is a git
# repository with one commit, whose tree the spec report names. In the cold
# shape, //:pass_test's result is relabelled //pkg:wrapped_test, a Go wrapper (an sh_test that runs
# its inner go_test), its test.log the inner's -test.v output, and leg/go-tests lists it, as
# ci-leg.sh prepare does; //:reports_test, which it does not list, is a shell harness.
checkout="$work/checkout"
mkdir -p "$checkout/.github/scripts" "$checkout/pkg"
cp "$tool" "$checkout/.github/scripts/"
printf 'module example.com/m/pkg\n' > "$checkout/pkg/go.mod"
git -C "$checkout" init -q
git -C "$checkout" add -A
git -C "$checkout" -c user.name=harness -c user.email=harness@example.com commit -q -m checkout
checkout_tree=$(git -C "$checkout" rev-parse 'HEAD^{tree}')
# stage_go <runner temp> [<jq edit>]: the cold shape so changed, and leg/go-tests.
stage_go() {
  stage cold "$1" ordinary "if .id.testResult[\"label\"] == \"//:pass_test\" then .id.testResult[\"label\"] = \"//pkg:wrapped_test\" else . end | ${2:-.}"
  printf '%s\n' 'exec ${PAGER:-/usr/bin/less} "$0" || exit 1' 'Executing tests from //pkg:wrapped_test' \
    '-----------------------------------------------------------------------------' \
    '=== RUN   TestOne' '--- PASS: TestOne (0.01s)' 'PASS' > "$1/bazel-out/k8-fastbuild/testlogs/pass_test/test.log"
  printf '%s\n' //pkg:wrapped_test > "$1/leg/go-tests"
}
# stage_go_pair <runner temp> [<jq edit>]: stage_go with a second listed Go test, //pkg:remote_test,
# which is the cold shape's //:reports_test so relabelled, its test.log the -test.v output of TestTwo.
# The BEP lists //pkg:wrapped_test's result before it, so BEP order is not label order.
stage_go_pair() {
  stage_go "$1" "if .id.testResult[\"label\"] == \"//:reports_test\" then .id.testResult[\"label\"] = \"//pkg:remote_test\" else . end | ${2:-.}"
  printf '%s\n' 'exec ${PAGER:-/usr/bin/less} "$0" || exit 1' 'Executing tests from //pkg:remote_test' \
    '-----------------------------------------------------------------------------' \
    '=== RUN   TestTwo' '--- PASS: TestTwo (0.02s)' 'PASS' > "$1/bazel-out/k8-fastbuild/testlogs/reports_test/test.log"
  printf '%s\n' //pkg:remote_test >> "$1/leg/go-tests"
}
# run_copy <runner temp> <argument>...: run_tool over the scratch checkout's copy.
run_copy() {
  local tool="$checkout/.github/scripts/leg-evidence.sh"
  run_tool "$@"
}

echo "case: an executed result of a wrapped Go test becomes its test2json events, and a shell harness's none"
temp="$work/go"
stage_go "$temp"
run_copy "$temp" test-arm64 1 ordinary
events="$temp/leg/ordinary/go-test-events"
file=bazel-test-arm64-1-pkg-wrapped_test-1-1-1.jsonl
check "exits 0" "$(is "$status" 0)"
check "one events file, the wrapper's, named as the bazel-test action named it" \
  "$(is "$(cd "$events" && ls -- *.jsonl)" "$file")"
check "its events are the inner's test, under the module's import path" \
  "$(is "$(jq -r 'select(.Test == "TestOne" and .Action == "pass") | .Package' "$events/$file")" example.com/m/pkg)"
check "no event keeps a conversion time" "$(is "$(jq -s 'any(.[]; has("Time"))' "$events/$file")" false)"
check "the package's Elapsed is the BEP attempt's duration" \
  "$(is "$(jq -c 'select(.Test == null and .Action == "pass") | .Elapsed' "$events/$file")" 0.288)"
check "the index names the file by the result's BEP id" \
  "$(is "$(jq -c '[.id["label"], .id.run, .id.shard, .id.attempt, .events]' "$events/bazel/test-arm64-1/executed.jsonl")" \
    "[\"//pkg:wrapped_test\",1,1,1,\"$file\"]")"
check "says it kept one" "$(contains "$out" "and 1 Go test events file(s)")"
check "the spec report is the wrapper's events file, byte for byte" \
  "$(cmp -s "$events/$file" "$temp/spec-report/report.jsonl" && echo true || echo false)"
check "says the report holds one result" "$(contains "$out" "its report.jsonl holds 1 Go test result(s)")"
check "the spec report's tree is the checkout's HEAD tree, and a line feed" \
  "$(is "$(od -An -c "$temp/spec-report/tree" | tr -d ' \n')" "$(printf '%s\\n' "$checkout_tree")")"

echo "case: a reused result of a Go test has no events"
temp="$work/go-cached"
stage_go "$temp" 'if .id.testResult["label"] == "//pkg:wrapped_test" then .testResult.cachedLocally = true else . end'
run_copy "$temp" test-arm64 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "writes no events" "$(is "$(test -e "$temp/leg/ordinary/go-test-events" && echo yes || echo no)" no)"

echo "case: the spec report holds each executed Go result's events file whole, in BEP order"
temp="$work/report-executed"
stage_go_pair "$temp"
run_copy "$temp" test-arm64 1 ordinary
events="$temp/leg/ordinary/go-test-events"
report="$temp/spec-report/report.jsonl"
cat "$events/bazel-test-arm64-1-pkg-wrapped_test-1-1-1.jsonl" "$events/bazel-test-arm64-1-pkg-remote_test-1-1-1.jsonl" > "$work/both.jsonl"
check "exits 0" "$(is "$status" 0)"
check "it is the two events files, whole, in the order the BEP lists the results" \
  "$(cmp -s "$work/both.jsonl" "$report" && echo true || echo false)"
check "its tests' passes come in BEP order, not label order" \
  "$(is "$(jq -r 'select(.Test and .Action == "pass") | .Test' "$report" | paste -sd ' ' -)" 'TestOne TestTwo')"
check "says the report holds two results" "$(contains "$out" "its report.jsonl holds 2 Go test result(s)")"
# The next case compares its report with this one; with no report here, its comparison fails.
if [ -f "$report" ]; then cp "$report" "$work/executed-report.jsonl"; fi

echo "case: a reused Go result, local or remote, is in the spec report, with no events file and no executed.jsonl line"
temp="$work/report-reused"
mkdir -p "$temp/leg"
printf '%s\n' //pkg:wrapped_test //pkg:remote_test > "$work/pair.txt"
run_tool "$temp" ledger test-arm64 1 ordinary "$work/pair.txt"
stage_go_pair "$temp" 'if .id.testResult["label"] == "//pkg:wrapped_test" then .testResult.cachedLocally = true
  elif .id.testResult["label"] == "//pkg:remote_test" then .testResult.executionInfo.cachedRemotely = true else . end'
run_copy "$temp" test-arm64 1 ordinary
events="$temp/leg/ordinary/go-test-events"
report="$temp/spec-report/report.jsonl"
check "exits 0" "$(is "$status" 0)"
check "the report holds both tests' passes, in BEP order" \
  "$(is "$(jq -r 'select(.Test and .Action == "pass") | .Test' "$report" | paste -sd ' ' -)" 'TestOne TestTwo')"
check "its bytes are those the executed run reported, converted the same way" \
  "$(cmp -s "$work/executed-report.jsonl" "$report" && echo true || echo false)"
check "neither reused result has an events file" "$(is "$(find "$events" -maxdepth 1 -type f | wc -l | tr -d ' ')" 0)"
check "neither adds a line to executed.jsonl" "$(is "$(size_of "$events/bazel/test-arm64-1/executed.jsonl")" 0)"
check "says it kept no events file and reports two results" \
  "$(contains "$out" "and 0 Go test events file(s) in $temp/leg/ordinary; its report.jsonl holds 2 Go test result(s)")"

echo "case: a reused Go result with no attempt duration is reported, its package's terminal event with no Elapsed"
temp="$work/report-reused-undated"
stage_go "$temp" 'if .id.testResult["label"] == "//pkg:wrapped_test" then .testResult.cachedLocally = true | del(.testResult.testAttemptDurationMillis, .testResult.testAttemptDuration) else . end'
run_copy "$temp" test-arm64 1 ordinary
report="$temp/spec-report/report.jsonl"
check "exits 0" "$(is "$status" 0)"
check "its test's pass is in the report" "$(is "$(jq -r 'select(.Test == "TestOne" and .Action == "pass") | .Package' "$report")" example.com/m/pkg)"
check "its package's terminal event has no Elapsed, which would time the conversion" \
  "$(is "$(jq -c 'select(.Test == null and .Action == "pass") | has("Elapsed")' "$report")" false)"
check "its test keeps the Elapsed its log gives" \
  "$(is "$(jq -c 'select(.Test == "TestOne" and .Action == "pass") | .Elapsed' "$report")" 0.01)"

echo "case: an executed Go result with no attempt duration still fails"
temp="$work/report-executed-undated"
stage_go "$temp" 'if .id.testResult["label"] == "//pkg:wrapped_test" then del(.testResult.testAttemptDurationMillis, .testResult.testAttemptDuration) else . end'
run_copy "$temp" test-arm64 1 ordinary
check "exits 1" "$(is "$status" 1)"
check "names the result" "$(contains "$err" "executed result //pkg:wrapped_test (1/1/1) has no testAttemptDurationMillis or testAttemptDuration")"

echo "case: a reused Go result whose test.log is not on the runner is named and left out of the report"
temp="$work/report-reused-gone"
stage_go_pair "$temp" 'if .id.testResult["label"] == "//pkg:wrapped_test" then .testResult.cachedLocally = true else . end'
rm -rf "$temp/bazel-out/k8-fastbuild/testlogs/pass_test"
run_copy "$temp" test-arm64 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "names it on stderr" \
  "$(contains "$err" "reused result //pkg:wrapped_test (1/1/1) has no test.log on this runner at file://$temp/bazel-out/k8-fastbuild/testlogs/pass_test/test.log; it is not in $temp/spec-report/report.jsonl")"
check "the report is the executed result's events file alone" \
  "$(cmp -s "$temp/leg/ordinary/go-test-events/bazel-test-arm64-1-pkg-remote_test-1-1-1.jsonl" "$temp/spec-report/report.jsonl" && echo true || echo false)"
check "says the report holds one result" "$(contains "$out" "its report.jsonl holds 1 Go test result(s)")"

echo "case: an executed Go result whose test.log is not on the runner still fails"
temp="$work/report-executed-gone"
stage_go "$temp"
rm -rf "$temp/bazel-out/k8-fastbuild/testlogs/pass_test"
run_copy "$temp" test-arm64 1 ordinary
check "exits 1" "$(is "$status" 1)"
check "names the result" "$(contains "$err" "executed result //pkg:wrapped_test (1/1/1) has no test.log on this runner at")"

echo "case: a shell harness in a Go module's package, which leg/go-tests does not list, is not in the report"
temp="$work/report-shell"
stage_go "$temp" 'if .id.testResult["label"] == "//:reports_test" then .id.testResult["label"] = "//pkg:shell_test" else . end'
run_copy "$temp" test-arm64 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "the report is the wrapper's events file alone" \
  "$(cmp -s "$temp/leg/ordinary/go-test-events/bazel-test-arm64-1-pkg-wrapped_test-1-1-1.jsonl" "$temp/spec-report/report.jsonl" && echo true || echo false)"

# names_outputs <runner temp> <label> <attempt path> <file>...: a jq edit by which the BEP names each
# file as a test output of label's result, under the attempt's outputs directory of the staged
# testlogs (`<target>/test.outputs` or `<target>/test_attempts/attempt_<n>.outputs`), as Bazel
# names an undeclared output.
names_outputs() {
  local temp=$1 label=$2 at=$3 entries="" file
  shift 3
  for file in "$@"; do
    entries+="${entries:+,}{\"name\":\"test.outputs/$file\",\"uri\":\"file://$temp/bazel-out/k8-fastbuild/testlogs/$at/$file\"}"
  done
  printf 'if .id.testResult["label"] == "%s" then .testResult.testActionOutput += [%s] else . end' "$label" "$entries"
}

echo "case: the go test reports the BEP names in a result's test outputs follow the Go results in the spec report, reused or not"
for execution in executed reused; do
  temp="$work/report-outputs-$execution"
  edit=$(names_outputs "$temp" //:reports_test reports_test/test.outputs formal-models.jsonl forced-order-AbC123.jsonl)
  [ "$execution" = executed ] || edit+=' | if .id.testResult["label"] == "//:reports_test" then .testResult.executionInfo.cachedRemotely = true else . end'
  stage_go "$temp" "$edit"
  outputs="$temp/bazel-out/k8-fastbuild/testlogs/reports_test/test.outputs"
  printf '%s\n' '{"Action":"start","Package":"models:fixture"}' '{"Action":"run","Package":"models:fixture","Test":"Safe"}' \
    '{"Action":"pass","Package":"models:fixture","Test":"Safe","Elapsed":1.2}' '{"Action":"pass","Package":"models:fixture","Elapsed":1.2}' > "$outputs/formal-models.jsonl"
  printf '%s\n' '{"Action":"run","Package":"example.com/m/pkg","Test":"TestForcedOrderHolds"}' \
    '{"Action":"pass","Package":"example.com/m/pkg","Test":"TestForcedOrderHolds","Elapsed":0.3}' '{"Action":"pass","Package":"example.com/m/pkg","Elapsed":0.4}' > "$outputs/forced-order-AbC123.jsonl"
  printf '%s\n' '{"Action":"pass","Package":"models:unnamed","Test":"Unnamed"}' > "$outputs/forced-order-elsewhere.json"
  run_copy "$temp" test-arm64 1 ordinary
  cat "$temp/leg/ordinary/go-test-events/bazel-test-arm64-1-pkg-wrapped_test-1-1-1.jsonl" "$outputs/formal-models.jsonl" "$outputs/forced-order-AbC123.jsonl" > "$work/go-and-outputs.jsonl"
  check "$execution: exits 0" "$(is "$status" 0)"
  check "$execution: the report is the Go result's events, then the model's report and the forced-order events, whole" \
    "$(cmp -s "$work/go-and-outputs.jsonl" "$temp/spec-report/report.jsonl" && echo true || echo false)"
  check "$execution: says the report holds two reports from test outputs" "$(contains "$out" "holds 1 Go test result(s) and 2 report(s) from test outputs")"
done

echo "case: a retried test's report in its outputs is each attempt's, in BEP order"
temp="$work/report-outputs-retried"
flaky="$temp/bazel-out/k8-fastbuild/testlogs/flaky_test"
stage flaky "$temp" ordinary "if .id.testResult == null then .
  elif .id.testResult.attempt == 1 then .testResult.testActionOutput += [{\"name\":\"test.outputs/formal-models.jsonl\",\"uri\":\"file://$flaky/test_attempts/attempt_1.outputs/formal-models.jsonl\"}]
  else .testResult.testActionOutput += [{\"name\":\"test.outputs/formal-models.jsonl\",\"uri\":\"file://$flaky/test.outputs/formal-models.jsonl\"}] end"
mkdir -p "$flaky/test_attempts/attempt_1.outputs"
printf '%s\n' '{"Action":"fail","Package":"models:fixture","Test":"Safe"}' > "$flaky/test_attempts/attempt_1.outputs/formal-models.jsonl"
printf '%s\n' '{"Action":"pass","Package":"models:fixture","Test":"Safe"}' > "$flaky/test.outputs/formal-models.jsonl"
run_copy "$temp" test-arm64 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "the report holds the failed attempt's report, then the passing one's" \
  "$(is "$(jq -r '.Action' "$temp/spec-report/report.jsonl" | paste -sd ' ' -)" 'fail pass')"

echo "case: a report in test outputs that is not JSON lines of objects, or not on the runner, is named and left out of the spec report"
temp="$work/report-outputs-broken"
stage_go "$temp" "$(names_outputs "$temp" //:reports_test reports_test/test.outputs formal-models.jsonl forced-order-gone.jsonl)"
model="$temp/bazel-out/k8-fastbuild/testlogs/reports_test/test.outputs/formal-models.jsonl"
printf '%s\n' '{"Action":"start","Package":"models:fixture"}' 'models: interrupted' > "$model"
run_copy "$temp" test-arm64 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "names the broken one on stderr" "$(contains "$err" "$model is no go test -json report; it is not in $temp/spec-report/report.jsonl")"
check "names the one not on the runner on stderr" \
  "$(contains "$err" "the test output file://$temp/bazel-out/k8-fastbuild/testlogs/reports_test/test.outputs/forced-order-gone.jsonl is not on this runner; it is not in $temp/spec-report/report.jsonl")"
check "the report is the wrapper's events file alone" \
  "$(cmp -s "$temp/leg/ordinary/go-test-events/bazel-test-arm64-1-pkg-wrapped_test-1-1-1.jsonl" "$temp/spec-report/report.jsonl" && echo true || echo false)"
check "says the report holds no report from test outputs" "$(contains "$out" "and 0 report(s) from test outputs")"

echo "case: a checkout git names no tree of writes no tree file, says so, and still writes the report"
temp="$work/report-no-git"
nogit="$work/checkout-no-git"
mkdir -p "$nogit/.github/scripts" "$nogit/pkg"
cp "$tool" "$nogit/.github/scripts/"
printf 'module example.com/m/pkg\n' > "$nogit/pkg/go.mod"
stage_go "$temp"
status=0
out=$(cd "$work" && RUNNER_TEMP="$temp" GIT_CEILING_DIRECTORIES="$work" bash "$nogit/.github/scripts/leg-evidence.sh" test-arm64 1 ordinary 2> "$work/err") || status=$?
err=$(< "$work/err")
check "exits 0" "$(is "$status" 0)"
check "names the missing tree" "$(contains "$err" "git names no tree of HEAD in $nogit, so the spec report holds no tree, and Dispatch refuses it")"
check "writes no tree file" "$(is "$(test -e "$temp/spec-report/tree" && echo yes || echo no)" no)"
check "still writes the report" "$(is "$(test -s "$temp/spec-report/report.jsonl" && echo yes || echo no)" yes)"

echo "case: a fresh run converts its executed Go results, skips its reused ones and writes no spec report"
temp="$work/report-fresh"
stage_go_pair "$temp" 'if .id.testResult["label"] == "//pkg:remote_test" then .testResult.executionInfo.cachedRemotely = true else . end'
mv "$temp/leg/ordinary" "$temp/leg/fresh"
rm -rf "$temp/bazel-out/k8-fastbuild/testlogs/reports_test"
run_copy "$temp" test-arm64 1 fresh
check "exits 0" "$(is "$status" 0)"
check "it converts the executed result" \
  "$(is "$(test -s "$temp/leg/fresh/go-test-events/bazel-test-arm64-1-pkg-wrapped_test-1-1-1.jsonl" && echo yes)" yes)"
check "it writes no report.jsonl" "$(is "$(find "$temp" -name report.jsonl | wc -l | tr -d ' ')" 0)"
check "it says nothing of a report" "$(is "$(contains "$out$err" report.jsonl)" false)"
check "it reads no reused result, so names none whose test.log is gone" "$(is "$(contains "$err" "reused result //pkg:remote_test")" false)"

echo "case: a leg with no list of its Go tests says so and converts nothing"
temp="$work/go-unlisted"
stage_go "$temp"
rm "$temp/leg/go-tests"
run_copy "$temp" test-arm64 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "names the missing list" "$(contains "$err" "no $temp/leg/go-tests (ci-leg.sh prepare writes it)")"
check "writes no events" "$(is "$(test -e "$temp/leg/ordinary/go-test-events" && echo yes || echo no)" no)"
check "still keeps every result" "$(is "$(wc -l < "$temp/leg/ordinary/test-results.jsonl" | tr -d ' ')" 3)"
check "writes an empty report.jsonl" "$(is "$(size_of "$temp/spec-report/report.jsonl")" 0)"

# The copy in the scratch checkout, a git repository, so the tree is written wherever this harness
# runs: the tool's own checkout is a Bazel sandbox under //.github/scripts:leg_evidence_test, and
# git names no tree there.
echo "case: a run that left no BEP has nothing to keep, and the ordinary run's report is empty"
temp="$work/none"
mkdir -p "$temp"
run_copy "$temp" test-arm64 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "says the BEP is missing" "$(contains "$out" "the ordinary run left no $temp/leg/ordinary/bep.json")"
check "writes the two files of the spec report outside leg/, report.jsonl empty, so the leg holds no ordinary run" \
  "$(is "$(cd "$temp" && find . -type f -printf '%P %s\n' | LC_ALL=C sort | paste -sd ' ' -)" "spec-report/report.jsonl 0 spec-report/tree 41")"
check "its tree is the checkout's HEAD tree" "$(is "$(< "$temp/spec-report/tree")" "$checkout_tree")"
temp="$work/none-fresh"
mkdir -p "$temp"
run_tool "$temp" test-arm64 1 fresh
check "a fresh run that left no BEP: exits 0" "$(is "$status" 0)"
check "  and writes nothing" "$(is "$(find "$temp" -type f | wc -l | tr -d ' ')" 0)"

echo "case: the ledger before Bazel starts, and the rest of it the evidence adds"
temp="$work/ledger"
mkdir -p "$temp/leg"
printf '%s\n' //pkg:wrapped_test //:pass_test > "$work/requested.txt"
run_tool "$temp" ledger test-arm64 1 ordinary "$work/requested.txt"
ledger="$temp/leg/ordinary/go-test-events/bazel"
check "ledger exits 0" "$(is "$status" 0)"
check "it names the one invocation" "$(is "$(cat "$ledger/invocations.jsonl")" '{"name":"test-arm64-1"}')"
check "its targets.txt is the labels the run requests" "$(is "$(cat "$ledger/test-arm64-1/targets.txt")" "$(cat "$work/requested.txt")")"
check "its executed.jsonl starts empty" "$(is "$(wc -c < "$ledger/test-arm64-1/executed.jsonl" | tr -d ' ')" 0)"
check "it writes no bep.json and no go-targets.txt" \
  "$(is "$(test -e "$ledger/test-arm64-1/bep.json" && echo bep)$(test -e "$ledger/test-arm64-1/go-targets.txt" && echo go)" "")"
stage_go "$temp" 'if .id.testResult["label"] == "//pkg:wrapped_test" then .testResult.cachedLocally = true else . end | if .id.targetConfigured["label"] == "//:pass_test" then .id.targetConfigured["label"] = "//pkg:wrapped_test" else . end'
run_copy "$temp" test-arm64 1 ordinary
check "the evidence exits 0" "$(is "$status" 0)"
check "it keeps the run's BEP beside the ledger" \
  "$(cmp -s "$temp/leg/ordinary/bep.json" "$ledger/test-arm64-1/bep.json" && echo true || echo false)"
check "go-targets.txt lists the configured Go test and no other target" \
  "$(is "$(cat "$ledger/test-arm64-1/go-targets.txt")" //pkg:wrapped_test)"
check "the reused result adds no line to executed.jsonl" "$(is "$(wc -c < "$ledger/test-arm64-1/executed.jsonl" | tr -d ' ')" 0)"

echo "case: a run with no ledger gets none from the evidence"
temp="$work/no-ledger"
stage_go "$temp" 'if .id.testResult["label"] == "//pkg:wrapped_test" then .testResult.cachedLocally = true else . end'
run_copy "$temp" test-arm64 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "writes no ledger" "$(is "$(test -e "$temp/leg/ordinary/go-test-events/bazel" && echo yes || echo no)" no)"

echo "case: a run it does not know, or a missing argument, is a usage error"
run_tool "$temp" test-arm64 1 cached
check "an unknown run exits 2" "$(is "$status" 2)"
check "names the usage" "$(contains "$err" "usage: leg-evidence.sh <job> <leg> <ordinary|fresh>")"
run_tool "$temp" test-arm64 1
check "two arguments exit 2" "$(is "$status" 2)"
run_tool "$temp" ledger test-arm64 1 ordinary
check "a ledger with no labels file exits 2" "$(is "$status" 2)"
check "names the ledger usage" "$(contains "$err" "leg-evidence.sh ledger <job> <leg> <ordinary|fresh> <labels file>")"

summary "leg-evidence.sh keeps each result's provenance, each target's testlogs, each executed Go test result's test2json events and the ordinary run's spec report beside a run's BEP"
