#!/usr/bin/env bash
# Tests for .github/scripts/leg-evidence.sh, the evidence a test leg keeps beside a run's BEP: each
# result's provenance in test-results.jsonl, each target's testlogs directory found by the test.log
# URI the BEP names, a run that left no BEP, a cut-off BEP, a directory that is gone or a URI that
# is no file path, and a usage it does not know.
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

echo "case: a run that left no BEP has nothing to keep"
temp="$work/none"
mkdir -p "$temp"
run_tool "$temp" test-arm64 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "says the BEP is missing" "$(contains "$out" "the ordinary run left no $temp/leg/ordinary/bep.json")"
check "writes nothing" "$(is "$(find "$temp" -type f | wc -l | tr -d ' ')" 0)"

echo "case: a run it does not know, or a missing argument, is a usage error"
run_tool "$temp" test-arm64 1 cached
check "an unknown run exits 2" "$(is "$status" 2)"
check "names the usage" "$(contains "$err" "usage: leg-evidence.sh <job> <leg> <ordinary|fresh>")"
run_tool "$temp" test-arm64 1
check "two arguments exit 2" "$(is "$status" 2)"

summary "leg-evidence.sh keeps each result's provenance and each target's testlogs beside a run's BEP"
