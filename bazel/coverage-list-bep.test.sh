#!/usr/bin/env bash
# Tests for bazel/coverage-list.py's two readers of a run under Bazel, split from
# coverage-list.test.sh, which holds --from-run, --compare and the jobs that run no unit:
# --from-bep lists the tests of the targets a run's legs ran, under the race flag and tags they ran
# with (a fresh run beside its ordinary one, a service owner's tests and a Go wrapper's inner under
# the public label, an owner whose inner the graph lacks fails), and reads the run's legs through
# the targets job's manifest (.github/scripts/leg_selection.py, whose contract
# leg_selection.test.sh holds): a started leg it lacks, or one short of its invocation or
# empty-part record, an artifact of a job the run did not start, another run's manifest and a call
# without --run are refused; --from-graph puts each test in its class's unit and holds what each
# wrapper runs (a deadline's src, a Go wrapper's inner test, a service owner's inner test or
# harness).
#
# The fixture under testdata/coverage-list/bep/ is a pull-request run (`gh run download
# 47158748266 -p 'bazel-bep-text-checks-*'`): the two legs of text-checks, each bep.json cut to its
# started event, its canonical command line and its testResult events (the text-checks leg's for
# six of its targets), each placed where a test leg's artifact holds its ordinary run
# (bazel-bep-<job>-<leg>/ordinary/bep.json, .github/scripts/ci-leg.sh): the text-checks leg as
# test-arm64's leg 1, the repository-walks leg (run under --config=race) as test-x86_64's leg 1;
# ci-targets/selection.json, the manifest the targets job writes for such a run, written here by
# hand; query.jsonl, `bazel query --output=streamed_jsonproto` of those targets at the head, each
# rule cut to its name, rule class, srcs, data and args. The checkouts and graphs each case reads
# are written here by hand, under $TMPDIR, and a stand-in Bazel answers each query from a fixture,
# so nothing here reaches Bazel or the network.
#
# Run from anywhere: bazel/coverage-list-bep.test.sh
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tool="$script_dir/coverage-list.py"
data="$script_dir/testdata/coverage-list"
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT

tab=$'\t'

# has <text> <line>: true when the text holds the line whole.
has() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }
# lacks <text> <regex>: true when no line of the text matches.
lacks() { grep -q -- "$2" <<<"$1" && echo false || echo true; }
# count <text> <regex>: the lines that match.
count() { grep -c -- "$2" <<<"$1" || true; }

# --------------------------------------------------------------------------------- --from-bep

# The checkout the head's jobs are read from, in ci.yaml's shape: each job's if: reads the event
# alone. targets runs a test file in a step of its own; pr-title runs only on a pull request; the
# three test jobs run their classes' units; ci-ok runs always.
root="$work/root-bep"
mkdir -p "$root/.github/workflows" "$root/scripts"
echo 'test("own", () => {});' > "$root/scripts/own.test.ts"
echo 'test("pr", () => {});' > "$root/scripts/pr-only.test.ts"
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on:
  pull_request:
  merge_group:
  workflow_dispatch:
    inputs:
      job:
        type: string
        default: ''
jobs:
  targets:
    runs-on: ubuntu-24.04
    steps:
      - name: Test the repository's own scripts
        run: bun test scripts/own.test.ts
  pr-title:
    if: ${{ github.event_name == 'pull_request' }}
    runs-on: ubuntu-24.04
    steps:
      - run: bun test scripts/pr-only.test.ts
  test-arm64:
    needs: targets
    if: ${{ github.event_name != 'workflow_dispatch' || inputs.job == 'test-arm64' }}
    runs-on: ubuntu-24.04-arm
    steps:
      - run: echo
  test-x86_64:
    needs: targets
    if: ${{ github.event_name != 'workflow_dispatch' || inputs.job == 'test-x86_64' }}
    runs-on: ubuntu-24.04
    steps:
      - run: echo
  test-browser:
    needs: targets
    if: ${{ github.event_name != 'workflow_dispatch' || inputs.job == 'test-browser' }}
    runs-on: ubuntu-24.04
    steps:
      - run: echo
  ci-ok:
    needs: [targets, pr-title, test-arm64, test-x86_64, test-browser]
    if: ${{ always() }}
    runs-on: ubuntu-24.04
    steps:
      - run: echo
YAML

# The stand-in Bazel: `query --output=streamed_jsonproto --query_file=<file>`, answered from
# $STUB_QUERY; each query's text is logged.
cat > "$work/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-}" = query ] || { echo "stand-in bazel: $* is no query" >&2; exit 2; }
for arg in "$@"; do
  case $arg in
    --query_file=*) cat "${arg#--query_file=}" >> "$STUB_LOG" ;;
  esac
done
[[ " $* " == *" --output=streamed_jsonproto "* ]] || { echo "stand-in bazel: no streamed_jsonproto" >&2; exit 2; }
cat "$STUB_QUERY"
STUB
chmod +x "$work/bazel"

# selected <dir> [<unstarted job>:<leg>]...: the ci-targets/selection.json of run 1, in the shape
# the targets job writes it (run_id and run_attempt strings, every test job with a leg): each
# bazel-bep-* directory <dir> holds is a leg of a started job, its labels the test results its
# ordinary/bep.json holds (none where it holds no such file); each argument adds an empty leg of a
# job that did not start, and a test job with no leg gets one. Unless STARTED is set, which names
# the started jobs instead.
selected() {
  local dir=$1 legs='{}' name job labels started=${STARTED-}
  shift
  for name in "$dir"/bazel-bep-*; do
    job=${name##*/bazel-bep-} labels='[]'
    [[ -f $name/ordinary/bep.json ]] &&
      labels=$(jq -c -s '[.[] | select(.id.testResult) | .id.testResult.label] | unique' "$name/ordinary/bep.json")
    legs=$(jq -c --arg job "${job%-*}" --arg leg "${job##*-}" --argjson labels "$labels" \
      '.[$job][$leg] = {labels: $labels}' <<<"$legs")
    [[ -n ${STARTED+set} ]] || started+=" ${job%-*}"
  done
  for name in "$@"; do
    legs=$(jq -c --arg job "${name%:*}" --arg leg "${name#*:}" '.[$job][$leg] = {labels: []}' <<<"$legs")
  done
  mkdir -p "$dir/ci-targets"
  jq -n --argjson legs "$legs" --arg started "$started" \
    '{run_id: "1", run_attempt: "1", complete: true,
      legs: ({"test-arm64": {"1": {labels: []}}, "test-x86_64": {"1": {labels: []}},
              "test-browser": {"1": {labels: []}}} + $legs),
      started: ($started | split(" ") | map(select(. != "")) | unique)}' > "$dir/ci-targets/selection.json"
}

# from_bep <dir> <run> <name>: the listing's exit status, stdout and stderr, in $status, $work/out
# and $work/err.
from_bep() {
  status=0
  BAZEL="$work/bazel" STUB_LOG="$work/stub-$3.log" STUB_QUERY="$data/bep/query.jsonl" \
    python3 "$tool" --from-bep "$1" ${2:+--run "$2"} --root "$root" > "$work/out" 2> "$work/err" || status=$?
}

echo "case: a run's BEP files list the tests of the targets its legs ran, each leg's job's class its unit"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$tool" --from-bep "$data/bep" --run 47158748266 --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "a leg run under --config=race lists its package with race on (the canonical command line)" \
  "$(has "$list" "go${tab}packages/envoy/internal/dispatch/api tags=- race=on${tab}test-x86_64/x86_64${tab}//packages/envoy/internal/dispatch/api:api_repository_walk_test (leg 1)")"
check "a plain leg lists its packages with race off" \
  "$(has "$list" "go${tab}packages/daemon/internal/textcheck tags=- race=off${tab}test-arm64/arm64${tab}//packages/daemon/internal/textcheck:textcheck_go_list_test (leg 1)")"
check "each Go target's package once: five" "$(is "$(count "$list" "^go${tab}")" 5)"
check "the job's step files hold no test" "$(lacks "$list" "text-checks_steps")"
check "each test job has a job line with its class's unit" \
  "$(is "$(count "$list" "^job${tab}test-\(arm64\|x86_64\|browser\)${tab}test-[a-z0-9_]*${tab}units \(arm64\|x86_64\|browser\)$")" 3)"
check "a job that runs no unit has one naming its own steps" \
  "$(has "$list" "job${tab}targets${tab}targets${tab}its own steps; it runs in every merge group")"
check "so does ci-ok, whose always() holds in a merge group" \
  "$(has "$list" "job${tab}ci-ok${tab}ci-ok${tab}its own steps; it runs in every merge group")"
check "a test file a step of such a job names is that job's" \
  "$(has "$list" "bun${tab}scripts/own.test.ts${tab}targets${tab}its step \"Test the repository's own scripts\" of .github/workflows/ci.yaml")"
check "a job a merge group does not run has no line, and its steps hold nothing" \
  "$(lacks "$list" "pr-title\|pr-only")"
check "one query, of the seven targets the legs ran" \
  "$(is "$(grep -o '//[^ )]*' "$work/stub.log" | sort -u | wc -l | tr -d ' ')" 7)"
check "and of the inner tests in their data" "$(contains "$(cat "$work/stub.log")" 'labels(data, $ran)')"

echo "case: a leg's fresh run is read beside its ordinary one"
mkdir -p "$work/bep-fresh"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$work/bep-fresh/"
mkdir -p "$work/bep-fresh/bazel-bep-test-arm64-1/fresh"
cp "$data/bep/bazel-bep-test-x86_64-1/ordinary/bep.json" "$work/bep-fresh/bazel-bep-test-arm64-1/fresh/bep.json"
selected "$work/bep-fresh"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub-fresh.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$tool" --from-bep "$work/bep-fresh" --run 1 --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "the fresh run's target is the leg's, under the race flag its command line gave" \
  "$(has "$list" "go${tab}packages/envoy/internal/dispatch/api tags=- race=on${tab}test-arm64/arm64${tab}//packages/envoy/internal/dispatch/api:api_repository_walk_test (leg 1)")"
check "and the ordinary run's targets are still listed" \
  "$(has "$list" "go${tab}packages/daemon/internal/textcheck tags=- race=off${tab}test-arm64/arm64${tab}//packages/daemon/internal/textcheck:textcheck_go_list_test (leg 1)")"

# The graph of the service owners bazel/go/defs.bzl and bazel/sh/defs.bzl write, as bazel query
# --output=streamed_jsonproto prints it: a Go owner's public service_test holds its ci-inner Go test
# in data and runs it through its manual runner, tagged ci-service-inner; a timed owner's public
# timed_service_test holds the inner too, with the deadline and its manual service_test before its
# args; a shell owner's service_test holds the harness runner and passes it the harness.
srule() {
  python3 - "$@" <<'PY'
import json
import sys

label, kind, tags, srcs, data, race, *args = sys.argv[1:]
listed = lambda text: [] if text == "-" else text.split(",")
attributes = [{"name": name, "stringListValue": value} for name, value in
              (("tags", listed(tags)), ("srcs", listed(srcs)), ("data", listed(data)), ("args", args))]
if race != "-":
    attributes.append({"name": "race", "stringValue": race})
print(json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": kind, "attribute": attributes}}))
PY
}
{
  srule //plain:plain_test go_test - //plain:plain_test.go //plain:all_files auto
  srule //db:store_test service_test block-network - \
    //db:fixture,//db:store_test_inner,//db:store_test_run,//bazel/go:service-test-run.sh - '-test.run=^TestKeep$'
  srule //db:store_test_run sh_test manual,ci-service-inner //bazel/go:service-test-run.sh //db:store_test_inner -
  srule //db:store_test_inner go_test ci-inner,manual //db:store_test.go //db:all_files on '-test.run=^TestKeep$'
  srule //db:timed_test timed_service_test block-network,deadline:900 - \
    //db:timed_test_service,//db:timed_test_inner,//db:timed_test_run - 900 '$(rootpath :timed_test_service)'
  srule //db:timed_test_service service_test manual,ci-service-inner - //db:timed_test_inner,//db:timed_test_run -
  srule //db:timed_test_run sh_test manual,ci-service-inner //bazel/go:service-test-run.sh //db:timed_test_inner -
  srule //db:timed_test_inner go_test ci-inner,manual //db:store_test.go //db:all_files auto
  srule //shell:db_test service_test block-network - //shell:db.test.sh,//bazel/sh:harness.sh,//:bazel_pins - \
    shell/db.test.sh
  srule //shell:db_test_inner sh_test manual,ci-service-inner //bazel/sh:harness.sh //shell:db.test.sh -
} > "$work/service-query.jsonl"

echo "case: the graph lists each service owner's tests under its public label"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub-service.log" STUB_QUERY="$work/service-query.jsonl" \
  python3 "$tool" --from-graph --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "keeps a plain Go test" "$(has "$list" "go${tab}plain tags=- race=off${tab}test-arm64/arm64${tab}//plain:plain_test")"
check "lists a Go owner's package, under its inner's race, by the owner's label" \
  "$(has "$list" "go${tab}db tags=- race=on${tab}test-arm64/arm64${tab}//db:store_test")"
check "lists a timed Go owner's package by the owner's label" \
  "$(has "$list" "go${tab}db tags=- race=off${tab}test-arm64/arm64${tab}//db:timed_test")"
check "lists a shell owner's harness by the owner's label" \
  "$(has "$list" "harness${tab}shell/db.test.sh${tab}test-arm64/arm64${tab}//shell:db_test")"
check "lists no runner as a harness" "$(lacks "$list" "service-test-run.sh")"
check "lists a shell owner as no Go test" "$(lacks "$list" "^go${tab}shell ")"
check "leaves no owner's internal test in no unit" "$(lacks "$list" "^target${tab}")"
check "lists no internal test as a holder" "$(lacks "$list" "_\(run\|service\|inner\)$")"

echo "case: the BEP lists each service owner's tests under its public label"
mkdir -p "$work/service-bep/bazel-bep-test-arm64-1/ordinary"
cat > "$work/service-bep/bazel-bep-test-arm64-1/ordinary/bep.json" <<'JSON'
{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"sections":[{"optionList":{"option":[{"combinedForm":"--@@rules_go+//go/config:tags=integration"},{"combinedForm":"--@@rules_go+//go/config:race=true"}]}}]}}
{"id":{"testResult":{"label":"//plain:plain_test"}},"testResult":{}}
{"id":{"testResult":{"label":"//db:store_test"}},"testResult":{"executionInfo":{"cachedRemotely":true}}}
{"id":{"testResult":{"label":"//db:timed_test"}},"testResult":{}}
{"id":{"testResult":{"label":"//shell:db_test"}},"testResult":{}}
JSON
selected "$work/service-bep"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub-service-bep.log" STUB_QUERY="$work/service-query.jsonl" \
  python3 "$tool" --from-bep "$work/service-bep" --run 1 --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "keeps a plain Go test's mode" \
  "$(has "$list" "go${tab}plain tags=integration race=on${tab}test-arm64/arm64${tab}//plain:plain_test (leg 1)")"
check "lists a reused Go owner's package by the owner's label" \
  "$(has "$list" "go${tab}db tags=integration race=on${tab}test-arm64/arm64${tab}//db:store_test (leg 1)")"
# Both owners run package db in one mode on this leg, so the list holds that package once, under
# the least of their labels: a row is (kind, test, where) with its least detail (Listing.add).
check "lists the package two owners run in one mode once, under the least label" \
  "$(is "$(printf '%s\n' "$list" | grep -c "^go${tab}db tags=integration race=on${tab}test-arm64/arm64${tab}")" 1)"
check "lists a shell owner's harness by the owner's label" \
  "$(has "$list" "harness${tab}shell/db.test.sh${tab}test-arm64/arm64${tab}//shell:db_test (leg 1)")"
check "lists a shell owner as no Go test" "$(lacks "$list" "^go${tab}shell ")"

echo "case: the BEP lists a timed Go owner's package under its own label"
# The timed owner alone on its leg, so its row is not another owner's of the same package and mode.
mkdir -p "$work/timed-bep/bazel-bep-test-arm64-1/ordinary"
cat > "$work/timed-bep/bazel-bep-test-arm64-1/ordinary/bep.json" <<'JSON'
{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"sections":[{"optionList":{"option":[{"combinedForm":"--@@rules_go+//go/config:tags=integration"},{"combinedForm":"--@@rules_go+//go/config:race=true"}]}}]}}
{"id":{"testResult":{"label":"//db:timed_test"}},"testResult":{}}
JSON
selected "$work/timed-bep"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub-timed-bep.log" STUB_QUERY="$work/service-query.jsonl" \
  python3 "$tool" --from-bep "$work/timed-bep" --run 1 --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "lists a timed Go owner's package by the owner's label" \
  "$(has "$list" "go${tab}db tags=integration race=on${tab}test-arm64/arm64${tab}//db:timed_test (leg 1)")"

echo "case: a service owner whose inner test the graph lacks is an error, not a clean list"
grep -v '"name": "//db:store_test_inner"' "$work/service-query.jsonl" > "$work/service-missing.jsonl"
check "the control: the fixture lost exactly the inner" \
  "$(is "$(($(wc -l < "$work/service-query.jsonl") - $(wc -l < "$work/service-missing.jsonl")))" 1)"
status=0
BAZEL="$work/bazel" STUB_LOG="$work/stub-service-missing.log" STUB_QUERY="$work/service-missing.jsonl" \
  python3 "$tool" --from-bep "$work/service-bep" --run 1 --root "$root" > /dev/null 2> "$work/err" || status=$?
check "exits 2" "$(is "$status" 2)"
check "names the owner" \
  "$(contains "$(cat "$work/err")" "//db:store_test: its service_test holds 0 inner tests the graph has and 0 harness runners in its data")"

echo "case: a BEP directory that names no job of the head is refused"
mkdir -p "$work/bep-odd"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$work/bep-odd/bazel-bep-text-checks-1"
selected "$work/bep-odd"
status=0
BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$tool" --from-bep "$work/bep-odd" --run 1 --root "$root" > /dev/null 2> "$work/err" || status=$?
check "exits 2" "$(is "$status" 2)"
check "names the directory" \
  "$(contains "$(cat "$work/err")" "bazel-bep-text-checks-1: no job of the head is bazel-bep-<job>-<leg> of it")"

# The manifest's contract (each route's started jobs, what a leg owes, a manifest from before
# `started`, each refusal) is tested once, in .github/scripts/leg_selection.test.sh; these cases
# hold that --from-bep reads its directory through it and refuses what it refuses.
echo "case: a BEP directory short of a leg its run started is partial, and refused as UNKNOWN"
mkdir -p "$work/bep-partial"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$data/bep/ci-targets" "$work/bep-partial/"
from_bep "$work/bep-partial" 47158748266 partial
check "exits 2 and lists nothing" "$(is "$status:$(wc -c < "$work/out")" 2:0)"
check "names the started leg it lacks as partial" \
  "$(contains "$(cat "$work/err")" "UNKNOWN: the run's selection says its route started this leg, and the run holds no artifact bazel-bep-test-x86_64-1: the sample is partial")"
check "and owes nothing of test-browser, which the run did not start" "$(is "$(contains "$(cat "$work/err")" 'test-browser')" false)"

echo "case: a named or release run starts one job, and the other jobs' empty legs owe nothing"
mkdir -p "$work/bep-named"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$work/bep-named/"
selected "$work/bep-named" test-x86_64:1 test-browser:1
from_bep "$work/bep-named" 1 named
check "lists the started job's tests, exits 0 and says nothing on stderr" \
  "$(is "$status:$(contains "$(cat "$work/out")" 'test-arm64/arm64'):$(cat "$work/err")" 0:true:)"

echo "case: a started leg is owed its invocation, or, where it ran no test, its empty-part record"
mkdir -p "$work/bep-owed"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$data/bep/bazel-bep-test-x86_64-1" "$work/bep-owed/"
selected "$work/bep-owed"
rm "$work/bep-owed/bazel-bep-test-x86_64-1/ordinary/bep.json"
printf '%064d\n' 0 > "$work/bep-owed/bazel-bep-test-x86_64-1/empty-part"
from_bep "$work/bep-owed" 1 owed
check "a leg with targets that kept only an empty-part record exits 2, named" \
  "$(is "$status:$(contains "$(cat "$work/err")" 'UNKNOWN: bazel-bep-test-x86_64-1 ran 1 target(s) and holds no ordinary/bep.json')" 2:true)"
mkdir -p "$work/bep-empty"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$work/bep-empty/"
mkdir -p "$work/bep-empty/bazel-bep-test-x86_64-1"
selected "$work/bep-empty"
from_bep "$work/bep-empty" 1 empty-unrecorded
check "a leg of no test with no empty-part record exits 2, named" \
  "$(is "$status:$(contains "$(cat "$work/err")" 'UNKNOWN: bazel-bep-test-x86_64-1 ran no test and holds no empty-part record')" 2:true)"
printf '%064d\n' 0 > "$work/bep-empty/bazel-bep-test-x86_64-1/empty-part"
from_bep "$work/bep-empty" 1 empty-recorded
check "with that leg's empty-part record, the list is complete and exits 0" "$(is "$status" 0)"

echo "case: every label of a started leg has a test result in its ordinary/bep.json, or the list is refused"
mkdir -p "$work/bep-unreported"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$data/bep/bazel-bep-test-x86_64-1" "$work/bep-unreported/"
selected "$work/bep-unreported"
manifest="$work/bep-unreported/ci-targets/selection.json"
jq '.legs["test-x86_64"]["1"].labels += ["//never/reported:x_test"]' "$manifest" > "$manifest.tmp" && mv "$manifest.tmp" "$manifest"
# The Go ledger keeps a copy of the file elsewhere in the artifact; it is no evidence of the run.
mkdir -p "$work/bep-unreported/bazel-bep-test-x86_64-1/ordinary/go-test-events/bazel/test-x86_64-1"
printf '{"id":{"testResult":{"label":"//never/reported:x_test"}},"testResult":{}}\n' \
  > "$work/bep-unreported/bazel-bep-test-x86_64-1/ordinary/go-test-events/bazel/test-x86_64-1/bep.json"
from_bep "$work/bep-unreported" 1 unreported
check "exits 2 naming the leg and the label, read from ordinary/bep.json alone" \
  "$(is "$status:$(contains "$(cat "$work/err")" "UNKNOWN: bazel-bep-test-x86_64-1's ordinary/bep.json holds no test result for 1 label(s) of its part: //never/reported:x_test")" 2:true)"

echo "case: a cut build-event file of a started leg is refused, naming it, not raised"
mkdir -p "$work/bep-cut"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$data/bep/bazel-bep-test-x86_64-1" "$work/bep-cut/"
selected "$work/bep-cut"
printf '{"id":{"testResult":{"label":"//pac' >> "$work/bep-cut/bazel-bep-test-x86_64-1/ordinary/bep.json"
from_bep "$work/bep-cut" 1 cut
check "exits 2 naming the leg's unreadable file, with no traceback" \
  "$(is "$status:$(contains "$(cat "$work/err")" "UNKNOWN: bazel-bep-test-x86_64-1's ordinary/bep.json cannot be read"):$(contains "$(cat "$work/err")" Traceback)" 2:true:false)"

echo "case: an artifact of a leg the run did not start, another run's manifest, and no --run are refused"
mkdir -p "$work/bep-foreign"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$data/bep/bazel-bep-test-x86_64-1" "$work/bep-foreign/"
STARTED=test-arm64 selected "$work/bep-foreign" test-x86_64:1
from_bep "$work/bep-foreign" 1 foreign
check "an artifact of a job the run did not start exits 2, named" \
  "$(is "$status:$(contains "$(cat "$work/err")" 'UNKNOWN: bazel-bep-test-x86_64-1 is no leg the run.s selection says its route started')" 2:true)"
from_bep "$data/bep" 2 other-run
check "a manifest of another run exits 2, named" "$(is "$status:$(contains "$(cat "$work/err")" 'names run 47158748266, not run 2')" 2:true)"
from_bep "$data/bep" "" no-run
check "--from-bep without --run exits 2" "$(is "$status:$(contains "$(cat "$work/err")" '--from-bep takes --run')" 2:true)"

# --------------------------------------------------------------------- --from-graph, the wrappers

# A head whose test targets are wrapped as bazel/go/defs.bzl, bazel/sh/defs.bzl and
# packages/envoy/scripts/defs.bzl write them, each public test an sh_test: race_test, a Go test
# given a deadline (deadline.sh runs its inner, a race build); smoke_test, a tagged Go wrapper
# given a deadline (deadline.sh runs wrapper.sh, which runs its inner, built with the smoke tag);
# scenario_test, a two-build scenario (deadline.sh runs dispatch-build-test.sh, which runs one
# test of its inner, built with the twobuild tag); checked_test, a checked Go wrapper with no
# deadline (wrapper.sh is its src and runs its inner, a plain build); walk_test, a harness given a
# deadline; and, unwrapped, plain_test, a go_test, and e2e_test, a step_test tagged browser and
# x86_64; tools_test, a with_tools_test with no deadline (with-tools.sh runs its inner, a plain
# build with the pulumilive tag), and tools_deadline_test, one given a deadline (deadline.sh runs with-tools.sh, which runs
# its inner, a race build), each naming its inner in its env's LEGION_WRAPPED_TEST; and two
# with_tools_tests whose env names a runner, not an inner: tools_harness_test (with-tools.sh runs
# harness.sh on pkg/tools.test.sh) and tools_bun_test, given a deadline (deadline.sh runs
# with-tools.sh, which runs the Bun runner's `bun test`). Each inner is tagged ci-inner and manual.
root="$work/root-wrap"
mkdir -p "$root/.github/workflows" "$root/pkg"
touch "$root/pkg/walk.test.sh" "$root/pkg/e2e.test.sh" "$root/pkg/tools.test.sh" "$root/pkg/b.test.ts"
cp "$work/root-bep/.github/workflows/ci.yaml" "$root/.github/workflows/ci.yaml"
# rule <label> <rule class> <tags> <srcs> <data> <race> <gotags> [<arg>...]: one rule as bazel
# query --output=streamed_jsonproto prints it; each list is comma-separated, - for none (and, for
# race, an attribute the rule does not have). RULE_ENV, where set, is its env's one entry, KEY=VALUE.
rule() {
  python3 - "$@" <<'PY'
import json
import os
import sys

label, kind, tags, srcs, data, race, gotags, *args = sys.argv[1:]
listed = lambda text: [] if text == "-" else text.split(",")
attributes = [{"name": name, "stringListValue": value} for name, value in
              (("tags", listed(tags)), ("srcs", listed(srcs)), ("data", listed(data)), ("gotags", listed(gotags)),
               ("args", args))]
if race != "-":
    attributes.append({"name": "race", "stringValue": race})
if os.environ.get("RULE_ENV"):
    key, _, value = os.environ["RULE_ENV"].partition("=")
    attributes.append({"name": "env", "stringDictValue": [{"key": key, "value": value}]})
print(json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": kind, "attribute": attributes}}))
PY
}
{
  rule //pkg:plain_test go_test - //pkg:plain_test.go //pkg:all_files auto -
  rule //pkg:race_test sh_test x86_64,deadline:900 //bazel/sh:deadline.sh //pkg:race_test_inner,//:bazel_pins - - \
    900 '$(rootpath :race_test_inner)'
  rule //pkg:race_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files on -
  rule //pkg:smoke_test sh_test deadline:300 //bazel/sh:deadline.sh \
    //bazel/go:wrapper.sh,//pkg:smoke_test_inner,//tools/bazelci/cmd/tagged-tests:tagged-tests - - \
    300 '$(rootpath //bazel/go:wrapper.sh)' --tagged '$(rootpath //tools/bazelci/cmd/tagged-tests)' smoke pkg \
    '$(rootpath :smoke_test_inner)'
  rule //pkg:smoke_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files auto smoke
  rule //pkg:scenario_test sh_test x86_64,deadline:1800 //bazel/sh:deadline.sh \
    //packages/envoy/scripts:dispatch-build-test.sh,//bazel/go:wrapper.sh,//pkg:scenario_inner - - \
    1800 '$(rootpath //packages/envoy/scripts:dispatch-build-test.sh)' --build DISPATCH_PREVIOUS_BUILD=previous \
    --wrapper '$(rootpath //bazel/go:wrapper.sh)' --check '$(rootpath //packages/envoy/scripts:require-one-go-test-pass.sh)' \
    --test TestOne '$(rootpath :scenario_inner)' -test.v=test2json
  rule //pkg:scenario_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files auto twobuild
  rule //pkg:checked_test sh_test x86_64 //bazel/go:wrapper.sh //pkg:checked_test_inner,//pkg:check.sh - - \
    --check '$(rootpath :check.sh)' '$(rootpath :checked_test_inner)'
  rule //pkg:checked_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files off -
  rule //pkg:walk_test sh_test deadline:600 //bazel/sh:deadline.sh //bazel/sh:harness.sh,//pkg:walk.test.sh - - \
    600 '$(rootpath //bazel/sh:harness.sh)' pkg/walk.test.sh
  rule //pkg:e2e_test sh_test browser,x86_64,no-sandbox //bazel/sh:checkout.sh //pkg:e2e.test.sh - - \
    --in pkg -- bash e2e.test.sh
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath :tools_test_inner)' \
    rule //pkg:tools_test sh_test - //bazel/tools:with-tools.sh //pkg:tools_test_inner,//bazel/tools:go - - \
    -test.run '^(TestOne)$$'
  rule //pkg:tools_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files off pulumilive
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath :tools_deadline_test_inner)' \
    rule //pkg:tools_deadline_test sh_test deadline:900 //bazel/sh:deadline.sh \
    //bazel/tools:with-tools.sh,//pkg:tools_deadline_test_inner,//bazel/tools:go - - \
    900 '$(rootpath //bazel/tools:with-tools.sh)'
  rule //pkg:tools_deadline_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files on -
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath //bazel/sh:harness.sh)' \
    rule //pkg:tools_harness_test sh_test - //bazel/tools:with-tools.sh \
    //bazel/sh:harness.sh,//pkg:tools.test.sh,//bazel/tools:codex - - \
    pkg/tools.test.sh codex
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath //bazel/bun:runner.sh)' \
    rule //pkg:tools_bun_test sh_test deadline:600 //bazel/sh:deadline.sh \
    //bazel/tools:with-tools.sh,//bazel/bun:runner.sh,//pkg:b.test.ts,//bazel/tools:codex - - \
    600 '$(rootpath //bazel/tools:with-tools.sh)' '$(rlocationpath @bun//:bun)' - pkg --junit -- bun test
} > "$work/wrap.jsonl"

echo "case: the head's graph puts each test in its class's unit and holds what each wrapper runs"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub-wrap.log" STUB_QUERY="$work/wrap.jsonl" \
  python3 "$tool" --from-graph --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "one query, of every test" "$(is "$(cat "$work/stub-wrap.log")" 'tests("//...") except labels(binaries, kind("^rig_binaries rule$", //...))')"
check "a go_test with no class tag is arm64's, its package under no tag and no race" \
  "$(has "$list" "go${tab}pkg tags=- race=off${tab}test-arm64/arm64${tab}//pkg:plain_test")"
check "a Go test given a deadline is its inner, a race build, under its own label and class" \
  "$(has "$list" "go${tab}pkg tags=- race=on${tab}test-x86_64/x86_64${tab}//pkg:race_test")"
check "a tagged Go wrapper given a deadline is its inner, under the inner's tag" \
  "$(has "$list" "go${tab}pkg tags=smoke race=off${tab}test-arm64/arm64${tab}//pkg:smoke_test")"
check "a two-build scenario is its inner, under the inner's tag" \
  "$(has "$list" "go${tab}pkg tags=twobuild race=off${tab}test-x86_64/x86_64${tab}//pkg:scenario_test")"
check "a checked Go wrapper with no deadline is its inner" \
  "$(has "$list" "go${tab}pkg tags=- race=off${tab}test-x86_64/x86_64${tab}//pkg:checked_test")"
check "a harness given a deadline holds its harness" \
  "$(has "$list" "harness${tab}pkg/walk.test.sh${tab}test-arm64/arm64${tab}//pkg:walk_test")"
check "a test tagged browser and x86_64 is browser's" \
  "$(has "$list" "harness${tab}pkg/e2e.test.sh${tab}test-browser/browser${tab}//pkg:e2e_test")"
check "a with_tools_test is the inner its env names, under its own label" \
  "$(has "$list" "go${tab}pkg tags=pulumilive race=off${tab}test-arm64/arm64${tab}//pkg:tools_test")"
check "a with_tools_test given a deadline is the inner its env names, a race build" \
  "$(has "$list" "go${tab}pkg tags=- race=on${tab}test-arm64/arm64${tab}//pkg:tools_deadline_test")"
check "a with_tools_test of a harness holds the harness its runner runs" \
  "$(has "$list" "harness${tab}pkg/tools.test.sh${tab}test-arm64/arm64${tab}//pkg:tools_harness_test")"
check "a with_tools_test of the Bun runner, given a deadline, holds the Bun files its run picks" \
  "$(has "$list" "bun${tab}pkg/b.test.ts${tab}test-arm64/arm64${tab}//pkg:tools_bun_test")"
check "no runner is held as a harness" "$(lacks "$list" "deadline.sh\|wrapper.sh\|dispatch-build-test.sh\|with-tools.sh\|runner.sh\|harness.sh")"
check "no inner test is a target of its own, and every test is in a unit" \
  "$(lacks "$list" "_inner\|^target${tab}\|${tab}no-unit${tab}")"
check "ten Go and harness tests, and one Bun file, in all" \
  "$(is "$(count "$list" "^\(go\|harness\)${tab}")/$(count "$list" "^bun${tab}")" 10/1)"

echo "case: a leg's BEP names a Go wrapper's public test, and its inner's package is listed under it"
# The BEP names the public test alone, an sh_test: Bazel posts no event of an inner, which no
# pattern names and which is manual.
mkdir -p "$work/bep-wrap/bazel-bep-test-x86_64-1/ordinary"
for label in //pkg:race_test //pkg:checked_test; do
  printf '{"id":{"testResult":{"label":"%s","run":1,"shard":1,"attempt":1}},"testResult":{"status":"PASSED"}}\n' "$label"
done > "$work/bep-wrap/bazel-bep-test-x86_64-1/ordinary/bep.json"
selected "$work/bep-wrap"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub-wrap-bep.log" STUB_QUERY="$work/wrap.jsonl" \
  python3 "$tool" --from-bep "$work/bep-wrap" --run 1 --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "one query, of the public tests the leg ran and the inner tests in their data" \
  "$(is "$(grep -c 'set(//pkg:checked_test //pkg:race_test) in $ran + attr(tags, "\\bci-inner\\b", labels(data, $ran))' "$work/stub-wrap-bep.log")" 1)"
check "a Go test given a deadline is its inner, a race build, under the public label" \
  "$(has "$list" "go${tab}pkg tags=- race=on${tab}test-x86_64/x86_64${tab}//pkg:race_test (leg 1)")"
check "a checked Go wrapper is its inner, a plain build" \
  "$(has "$list" "go${tab}pkg tags=- race=off${tab}test-x86_64/x86_64${tab}//pkg:checked_test (leg 1)")"
check "no inner test is listed of its own" "$(lacks "$list" "_inner")"

summary "coverage-list.py lists a run's tests from its BEP files and its legs' manifest, and the head's from its graph"
