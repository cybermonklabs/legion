#!/usr/bin/env bash
# Tests for .github/scripts/leg-evidence.sh, the evidence a test leg keeps beside a run's BEP: each
# result's provenance in test-results.jsonl, each target's testlogs directory found by the test.log
# URI the BEP names, each failed action's stderr the BEP names, the test2json events of each
# executed result of a Go test leg/go-tests lists (a wrapper's among them, a reused result's and an
# unlisted shell harness's not), converted with the Go SDK's test2json leg/test2json names and never
# a go on PATH (a stand-in go first on PATH records each call and fails), a leg whose leg/test2json
# is missing, a leg with no such list, a run that left no BEP, a cut-off BEP, a directory or file
# that is gone or a URI that is no file path, and a usage it does not know.
#
# The fixture BEPs are Bazel's own, captured with --nobuild_event_json_file_path_conversion
# (tools/bazelci/testdata/bazel/<shape>/command.txt): cold, three targets that ran (one of an
# external repository, one with test outputs), and flaky, a test whose first attempt failed and
# whose second passed. Each is staged as the Go tests of tools/bazelci/bep stage it: its testlogs
# copied under $TMPDIR (mktemp -d honours it) and every URI into the captured testlogs directory
# pointed at the copy.
#
# LEG_EVIDENCE_TEST_TEST2JSON names the Go SDK's test2json: the target passes //bazel/go:test2json,
# from the root of the runfiles; run outside Bazel, set it to a test2json of your own (an absolute
# path), such as one built into a new directory: `d=$(mktemp -d) && go build -o "$d/test2json"
# cmd/test2json`.
#
# Run from anywhere: LEG_EVIDENCE_TEST_TEST2JSON=<test2json> .github/scripts/leg-evidence.test.sh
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
  cp -R "$shapes/$shape/testlogs/." "$testlogs/" && chmod -R u+w "$testlogs" || return 1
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

echo "case: each failed action's stderr is kept by its base name, before the next Bazel command empties bazel-out/_tmp/actions"
temp="$work/stderr"
stage cold "$temp" ordinary
actions="$temp/bazel-out/_tmp/actions"
mkdir -p "$actions"
printf 'pkg/a.go:3:2: undefined: b\n' > "$actions/stderr-7"
for uri in "file://$actions/stderr-7" "file://$actions/stderr-9" bytestream://cache/blobs/0/1; do
  jq -c -n --arg uri "$uri" '{id: {actionCompleted: {primaryOutput: "bazel-out/k8-fastbuild/bin/pkg/a.o", label: "//pkg:a"}}, action: {exitCode: 1, stderr: {name: "stderr", uri: $uri}}}'
done >> "$temp/leg/ordinary/bep.json"
run_tool "$temp" test-arm64 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "keeps the stderr by its base name" "$(is "$(cat "$temp/leg/ordinary/action-stderr/stderr-7")" 'pkg/a.go:3:2: undefined: b')"
check "keeps only the stderr that is on the runner" "$(is "$(ls "$temp/leg/ordinary/action-stderr")" stderr-7)"
check "names the stderr that is gone" "$(contains "$err" "action stderr $actions/stderr-9 is not on this runner; not copied")"
check "names the URI that is no file path" "$(contains "$err" "action stderr bytestream://cache/blobs/0/1 is no file:// path; not copied")"
check "says what it kept" "$(contains "$out" "kept 1 ordinary action stderr file(s)")"
check "a run with no failed action keeps none" "$(is "$(test -e "$work/cold/leg/fresh/action-stderr" && echo yes || echo no)" no)"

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
# (example.com/m/pkg), since the script finds a package's module from its own place. In the cold
# shape, //:pass_test's result is relabelled //pkg:wrapped_test, a Go wrapper (an sh_test that runs
# its inner go_test), its test.log the inner's -test.v output, and leg/go-tests lists it, as
# ci-leg.sh prepare does; //:reports_test, which it does not list, is a shell harness.
checkout="$work/checkout"
mkdir -p "$checkout/.github/scripts" "$checkout/pkg"
cp "$tool" "$checkout/.github/scripts/"
printf 'module example.com/m/pkg\n' > "$checkout/pkg/go.mod"
case ${LEG_EVIDENCE_TEST_TEST2JSON:?the Go SDK test2json the target passes (the header says how to run this harness)} in
  /*) test2json=$LEG_EVIDENCE_TEST_TEST2JSON ;;
  *) test2json="$script_dir/../../$LEG_EVIDENCE_TEST_TEST2JSON" ;;
esac
[ -x "$test2json" ] || { echo "leg-evidence.test.sh: LEG_EVIDENCE_TEST_TEST2JSON names no program: $test2json" >&2; exit 1; }
# A stand-in go first on PATH for the Go cases, which records each call in $go_calls and fails: the
# script converts with the test2json leg/test2json names and runs no go.
standin="$work/standin"
go_calls="$work/go-calls"
mkdir -p "$standin"
cat > "$standin/go" <<EOF
#!/usr/bin/env bash
printf 'go %s\n' "\$*" >> "$go_calls"
exit 97
EOF
chmod +x "$standin/go"
# stage_go <runner temp> [<jq edit>]: the cold shape so changed, leg/go-tests, and leg/test2json
# naming the Go SDK's test2json, as ci-leg.sh prepare writes them.
stage_go() {
  stage cold "$1" ordinary "if .id.testResult[\"label\"] == \"//:pass_test\" then .id.testResult[\"label\"] = \"//pkg:wrapped_test\" else . end | ${2:-.}"
  printf '%s\n' 'exec ${PAGER:-/usr/bin/less} "$0" || exit 1' 'Executing tests from //pkg:wrapped_test' \
    '-----------------------------------------------------------------------------' \
    '=== RUN   TestOne' '--- PASS: TestOne (0.01s)' 'PASS' > "$1/bazel-out/k8-fastbuild/testlogs/pass_test/test.log"
  printf '%s\n' //pkg:wrapped_test > "$1/leg/go-tests"
  printf '%s\n' "$test2json" > "$1/leg/test2json"
}
# run_copy <runner temp> <argument>...: run_tool over the scratch checkout's copy, with the
# stand-in go first on PATH and $go_calls emptied first.
run_copy() {
  local tool="$checkout/.github/scripts/leg-evidence.sh" path=$PATH
  : > "$go_calls"
  PATH="$standin:$PATH"
  run_tool "$@"
  PATH=$path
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
check "runs no go: the Go SDK's test2json leg/test2json names converts" "$(is "$(cat "$go_calls")" "")"

echo "case: an executed Go result with no test2json named in leg/test2json fails, naming it, and runs no go"
for record in missing empty gone; do
  temp="$work/go-no-test2json-$record"
  stage_go "$temp"
  case $record in
    missing) rm "$temp/leg/test2json"; held="it is missing" ;;
    empty) : > "$temp/leg/test2json"; held='it holds ""' ;;
    gone) printf '%s\n' "$work/no-such-test2json" > "$temp/leg/test2json"; held="it holds \"$work/no-such-test2json\"" ;;
  esac
  run_copy "$temp" test-arm64 1 ordinary
  check "leg/test2json $record: exits 1" "$(is "$status" 1)"
  check "  names the record, what it holds and who writes it" \
    "$(contains "$err" "$temp/leg/test2json names no executable ($held; ci-leg.sh prepare builds //bazel/go:test2json")"
  check "  runs no go" "$(is "$(cat "$go_calls")" "")"
  check "  still keeps every result" "$(is "$(wc -l < "$temp/leg/ordinary/test-results.jsonl" | tr -d ' ')" 3)"
done

echo "case: a reused result of a Go test has no events"
temp="$work/go-cached"
stage_go "$temp" 'if .id.testResult["label"] == "//pkg:wrapped_test" then .testResult.cachedLocally = true else . end'
run_copy "$temp" test-arm64 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "writes no events" "$(is "$(test -e "$temp/leg/ordinary/go-test-events" && echo yes || echo no)" no)"

echo "case: a leg with no list of its Go tests says so and converts nothing"
temp="$work/go-unlisted"
stage_go "$temp"
rm "$temp/leg/go-tests"
run_copy "$temp" test-arm64 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "names the missing list" "$(contains "$err" "no $temp/leg/go-tests (ci-leg.sh prepare writes it)")"
check "writes no events" "$(is "$(test -e "$temp/leg/ordinary/go-test-events" && echo yes || echo no)" no)"
check "still keeps every result" "$(is "$(wc -l < "$temp/leg/ordinary/test-results.jsonl" | tr -d ' ')" 3)"

echo "case: a run that left no BEP has nothing to keep"
temp="$work/none"
mkdir -p "$temp"
run_tool "$temp" test-arm64 1 ordinary
check "exits 0" "$(is "$status" 0)"
check "says the BEP is missing" "$(contains "$out" "the ordinary run left no $temp/leg/ordinary/bep.json")"
check "writes nothing" "$(is "$(find "$temp" -type f | wc -l | tr -d ' ')" 0)"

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

echo "case: a run with no ledger whose Go result executed gets an index and no ledger"
temp="$work/no-ledger-executed"
stage_go "$temp"
run_copy "$temp" test-arm64 1 ordinary
index="$temp/leg/ordinary/go-test-events/bazel/test-arm64-1"
check "exits 0" "$(is "$status" 0)"
check "the executed result's index is kept" "$(is "$(wc -l < "$index/executed.jsonl" | tr -d ' ')" 1)"
check "no bep.json, go-targets.txt or invocations.jsonl, which only the ledger form starts" \
  "$(is "$(test -e "$index/bep.json" && echo bep)$(test -e "$index/go-targets.txt" && echo go)$(test -e "$temp/leg/ordinary/go-test-events/bazel/invocations.jsonl" && echo inv)" "")"
check "says nothing of a ledger" "$(is "$(grep -c "Go ledger names" <<<"$out")" 0)"

echo "case: a run it does not know, or a missing argument, is a usage error"
run_tool "$temp" test-arm64 1 cached
check "an unknown run exits 2" "$(is "$status" 2)"
check "names the usage" "$(contains "$err" "usage: leg-evidence.sh <job> <leg> <ordinary|fresh>")"
run_tool "$temp" test-arm64 1
check "two arguments exit 2" "$(is "$status" 2)"
run_tool "$temp" ledger test-arm64 1 ordinary
check "a ledger with no labels file exits 2" "$(is "$status" 2)"
check "names the ledger usage" "$(contains "$err" "leg-evidence.sh ledger <job> <leg> <ordinary|fresh> <labels file>")"

summary "leg-evidence.sh keeps each result's provenance, each target's testlogs and each executed Go test result's test2json events beside a run's BEP"
