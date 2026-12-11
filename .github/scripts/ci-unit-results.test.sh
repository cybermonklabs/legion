#!/usr/bin/env bash
# Tests ci_unit_results.py's declared proofs and generic unit aggregate through their CLI.
# Each case copies one selector plan and leg artifact, then changes its declarations, native
# reports, command line or provenance to check the JSON verdict, exit status and refusal.
# The admit-fixed-trace cases copy a second artifact, a daemon-go/legs leg, and read the
# committed declarations, so they also hold that proof's declared target, case and policy.
# Fixtures and outputs stay under $TMPDIR; no case runs Bazel or reaches the network.
#
# Run from anywhere: bash .github/scripts/ci-unit-results.test.sh
# CI runs it in ci.yaml's test job through the harness pool.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../.." && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export PYTHONDONTWRITEBYTECODE=1
head=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa

# One rules_go target and one browser target belong to the same planned leg. Bazel writes a
# test.xml stub beside the browser report; the extra row keeps a report readable when a case
# removes only the required row.
python3 - "$work/base" "$head" <<'PY'
import json
from pathlib import Path
import sys

root = Path(sys.argv[1])
root.mkdir()


def write_json(path, value):
    path.write_text(json.dumps(value) + "\n")


write_json(root / "proofs.json", {"schema": 1, "proofs": {"demo": {
    "name": "demo / unit demo/demo", "unit": "demo/demo",
    "refuse_name_filters": True, "refuse_test_env": ["PRODUCTION_RENDER_OUT"],
    "targets": {"//go:go_test": ["TestOne", "TestOne/sub_case"],
                "//web:web_test": ["rows.e2e.ts > a row > works"]},
}}})
write_json(root / "changes.json", {
    "result": "success", "outputs": {"bazel_units": json.dumps({"demo": {"demo": [1]}})},
})
reached = root / "reached" / "demo"
reached.mkdir(parents=True)
targets = "//go:go_test\n//web:web_test\n"
(reached / "demo.1.txt").write_text(targets)
leg = root / "evidence" / "bazel-bep-demo-demo-1"
go = leg / "testlogs" / "go" / "go_test"
web = leg / "testlogs" / "web" / "web_test" / "test.outputs"
go.mkdir(parents=True)
web.mkdir(parents=True)
(leg / "targets.txt").write_text(targets)
write_json(leg / "provenance.json", {
    "schema": 1, "kind": "bazel-leg", "job": "demo", "unit": "demo", "leg": "1",
    "head": sys.argv[2], "run_id": "9", "run_attempt": "2",
})
(go / "test.xml").write_text(
    '<testsuites><testsuite name="go"><testcase name="TestOne"/>'
    '<testcase name="TestOne/sub_case"/></testsuite></testsuites>\n'
)
(web.parent / "test.xml").write_text(
    '<testsuites><testsuite name="web"><testcase name="//web:web_test"/></testsuite></testsuites>\n'
)
write_json(web / "playwright-report.json", {"suites": [{
    "title": "rows.e2e.ts", "suites": [{"title": "a row", "specs": [
        {"title": "works", "tests": [
            {"expectedStatus": "passed", "status": "expected",
             "results": [{"status": "passed", "retry": 0}]},
            {"expectedStatus": "passed", "status": "flaky",
             "results": [{"status": "failed", "retry": 0}, {"status": "passed", "retry": 1}]},
        ]},
        {"title": "another row", "tests": [
            {"expectedStatus": "passed", "status": "expected",
             "results": [{"status": "passed", "retry": 0}]},
        ]},
    ]}],
}]})
events = [
    {"id": {"started": {}}, "started": {"command": "test"}},
    {"id": {"structuredCommandLine": {}}, "structuredCommandLine": {
        "commandLineLabel": "canonical", "sections": [],
    }},
]
for label, reports in (
    ("//go:go_test", {"test.xml": go / "test.xml"}),
    ("//web:web_test", {"test.xml": web.parent / "test.xml",
                       "test.outputs/playwright-report.json": web / "playwright-report.json"}),
):
    events.append({"id": {"testResult": {"label": label}}, "testResult": {
        "status": "PASSED", "testActionOutput": [
            {"name": name, "uri": report.as_uri()} for name, report in reports.items()
        ],
    }})
    events.append({"id": {"testSummary": {"label": label}}, "testSummary": {
        "overallStatus": "PASSED", "totalRunCount": 1,
    }})
events.append({"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": 0}}, "lastMessage": True})
(leg / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
PY

new_fixture() {
  fixture="$work/$1"
  cp -R "$work/base" "$fixture"
  leg="$fixture/evidence/bazel-bep-demo-demo-1"
  xml="$leg/testlogs/go/go_test/test.xml"
  playwright="$leg/testlogs/web/web_test/test.outputs/playwright-report.json"
}

# Compact output preserves the BEP's one-event-per-line format as well as ordinary JSON.
change_json() {
  local path="$1" query="$2"
  shift 2
  jq -c "$@" "$query" "$path" > "$fixture/changed.json"
  mv -- "$fixture/changed.json" "$path"
}

command_options() {
  change_json "$leg/bep.json" '
    if .structuredCommandLine.commandLineLabel == "canonical" then
      .structuredCommandLine.sections = [{optionList: {option: $options}}]
    else . end' --argjson options "$1"
}

run_results() {
  local mode="$1"
  shift
  status=0
  out=$(GITHUB_STEP_SUMMARY="$fixture/step-summary.md" python3 "$root/.github/scripts/ci_unit_results.py" "$mode" \
    --changes "$fixture/changes.json" --reached "$fixture/reached" \
    --proofs "$fixture/proofs.json" --github-output "$fixture/github-output" \
    "$@" 2> "$fixture/stderr") || status=$?
}

run_evaluate() {
  run_results evaluate --evidence "$fixture/evidence" --result success \
    --head "$head" --run-id 9 --run-attempt 2 "$@"
}

# Check one JSON object, never a matching fragment among other stdout, and print the actual
# verdict and stderr on failure so a failed case keeps the evaluator's explanation.
result_is() {
  local state="$1" expected_status="$2" query="$3"
  shift 3
  if [[ "$status" == "$expected_status" ]] && jq -se --arg state "$state" \
    "length == 1 and (.[0] | (.state == \$state) and ($query))" --args -- "$@" <<< "$out" > /dev/null; then
    echo true
  else
    printf '    expected %s, exit %s; got exit %s: %s\n' "$state" "$expected_status" "$status" "$out" >&2
    cat "$fixture/stderr" >&2
    echo false
  fi
}

refuses() {
  result_is refused 1 '(.reasons | join("\n")) as $reason |
    all($ARGS.positional[]; . as $word | $reason | contains($word))' "$@"
}

new_fixture planned
run_results plan --proof demo
check "a declared proof is planned and names its leg artifact" \
  "$([[ $(result_is planned 0 '.name == "demo / unit demo/demo" and .unit == "demo/demo" and .planned_legs == [1]') == true ]] &&
    [[ $(< "$fixture/github-output") == *$'\nartifact-name=bazel-bep-demo-demo-1\n'* ]] && echo true || echo false)"

new_fixture unselected-target
printf '//go:go_test\n' > "$fixture/reached/demo/demo.1.txt"
run_results plan --proof demo
check "a proof missing a required target from the plan is absent" \
  "$(result_is absent 0 'any(.reasons[]; contains("//web:web_test"))')"

new_fixture proven
run_evaluate --proof demo
provenance=$(< "$leg/provenance.json")
check "complete native evidence is proven and records provenance and every required case" \
  "$(result_is proven 0 ".legs[\"1\"].provenance == $provenance and .assertions == {
    \"//go:go_test\": [\"TestOne\", \"TestOne/sub_case\"],
    \"//web:web_test\": [\"rows.e2e.ts > a row > works\"]}")"

for outcome in skipped failure missing; do
  new_fixture "go-$outcome"
  python3 - "$xml" "$outcome" <<'PY'
from pathlib import Path
import sys
import xml.etree.ElementTree as ET

path, outcome = Path(sys.argv[1]), sys.argv[2]
tree = ET.parse(path)
suite = tree.getroot().find("testsuite")
case = suite.find("testcase[@name='TestOne/sub_case']")
if outcome == "missing":
    suite.remove(case)
else:
    ET.SubElement(case, outcome)
tree.write(path)
PY
  run_evaluate --proof demo
  check "a required rules_go case reported $outcome is refused with its target, case and declarations" \
    "$(refuses '//go:go_test' 'TestOne/sub_case' "$fixture/proofs.json")"
done

for outcome in skipped unexpected missing; do
  new_fixture "playwright-$outcome"
  if [[ "$outcome" == missing ]]; then
    change_json "$playwright" 'del(.suites[0].suites[0].specs[0])'
  else
    # Change the second test: one expected test cannot hide another test's failed status.
    change_json "$playwright" '.suites[0].suites[0].specs[0].tests[1].status = $status' --arg status "$outcome"
  fi
  run_evaluate --proof demo
  check "a required Playwright row reported $outcome is refused with its target, case and declarations" \
    "$(refuses '//web:web_test' 'rows.e2e.ts > a row > works' "$fixture/proofs.json")"
done

new_fixture playwright-expected-failure
change_json "$playwright" '
  .suites[0].suites[0].specs[0].tests[1] |=
    (.expectedStatus = "failed" | .status = "expected" | .results = [{"status": "failed", "retry": 0}])'
run_evaluate --proof demo
check "an expected Playwright failure is refused with its target, case and declarations" \
  "$(refuses '//web:web_test' 'rows.e2e.ts > a row > works' "$fixture/proofs.json")"

new_fixture playwright-missing-results
change_json "$playwright" 'del(.suites[0].suites[0].specs[0].tests[1].results)'
run_evaluate --proof demo
check "a required Playwright row missing results is refused with its target, case and declarations" \
  "$(refuses '//web:web_test' 'rows.e2e.ts > a row > works' "$fixture/proofs.json")"

new_fixture playwright-empty-results
change_json "$playwright" '.suites[0].suites[0].specs[0].tests[1].results = []'
run_evaluate --proof demo
check "a required Playwright row with empty results is refused with its target, case and declarations" \
  "$(refuses '//web:web_test' 'rows.e2e.ts > a row > works' "$fixture/proofs.json")"

new_fixture playwright-failed-final-attempt
change_json "$playwright" '
  .suites[0].suites[0].specs[0].tests[1] |= (.status = "expected" | .results[-1].status = "failed")'
run_evaluate --proof demo
check "an expected Playwright row whose final attempt failed is refused with its target, case and declarations" \
  "$(refuses '//web:web_test' 'rows.e2e.ts > a row > works' "$fixture/proofs.json")"

new_fixture playwright-unknown-status
change_json "$playwright" '.suites[0].suites[0].specs[0].tests[1].status = "unrecognised-status"'
run_evaluate --proof demo
check "an unknown Playwright status is refused by name" "$(refuses 'unknown status' 'unrecognised-status')"

new_fixture playwright-repeated-row
change_json "$playwright" '.suites[0].suites[0].specs += [.suites[0].suites[0].specs[0]]'
run_evaluate --proof demo
check "a repeated Playwright row name is refused" "$(refuses 'repeats case' 'rows.e2e.ts > a row > works')"

new_fixture no-native-report
rm -- "$xml"
change_json "$leg/bep.json" '
  if .id.testResult.label == "//go:go_test" then .testResult.testActionOutput = [] else . end'
run_evaluate --proof demo
check "a target with neither native report is refused" "$(refuses '//go:go_test' 'no native report')"

new_fixture playwright-over-bazel-xml
run_evaluate --proof demo
check "the Playwright report is proven beside Bazel's stub test.xml" \
  "$(result_is proven 0 '.assertions["//web:web_test"] == ["rows.e2e.ts > a row > works"]')"
change_json "$fixture/proofs.json" '.proofs.demo.targets["//web:web_test"] += ["//web:web_test"]'
run_evaluate --proof demo
check "Bazel's stub testcase cannot satisfy a Playwright proof" \
  "$(refuses "missing passing assertions of $fixture/proofs.json proof 'demo': //web:web_test")"

new_fixture omitted-target
# A whole leg selects both required targets by pattern but executes only the Go target.
printf 'whole\n//...\n' > "$fixture/reached/demo/demo.1.txt"
printf '//go:go_test\n' > "$leg/targets.txt"
change_json "$leg/bep.json" 'select((.id.testResult.label // .id.testSummary.label // "") != "//web:web_test")'
run_evaluate --proof demo
check "a required target planned but omitted from execution is refused by name" \
  "$(refuses '//web:web_test' 'planned but omitted from execution' "$fixture/proofs.json")"

new_fixture name-filter
command_options '[{"optionName":"test_filter","optionValue":"TestOne"}]'
run_evaluate --proof demo
check "refuse_name_filters refuses a canonical --test_filter" "$(refuses 'test-name filter')"

new_fixture refused-test-env
command_options '[{"optionName":"test_env","optionValue":"PRODUCTION_RENDER_OUT=render"}]'
run_evaluate --proof demo
check "refuse_test_env refuses PRODUCTION_RENDER_OUT by name" "$(refuses '--test_env' 'PRODUCTION_RENDER_OUT')"

new_fixture no-command-policy
change_json "$fixture/proofs.json" 'del(.proofs.demo.refuse_name_filters, .proofs.demo.refuse_test_env)'
command_options '[{"optionName":"test_filter","optionValue":"TestOne"},
                  {"optionName":"test_env","optionValue":"PRODUCTION_RENDER_OUT=render"}]'
run_evaluate --proof demo
check "a proof declaring neither command-line policy permits both options" "$(result_is proven 0 true)"

new_fixture reuse-without-policy
change_json "$leg/bep.json" '
  if .id.testResult.label == "//go:go_test" then .testResult.executionInfo.cachedRemotely = true else . end'
run_evaluate --proof demo
check "a proof declaring neither refuse_reused nor require_test_env counts a reused result and needs no variable" \
  "$(result_is proven 0 'any(.legs["1"].results[]; .id.label == "//go:go_test" and .execution == "reused-remote")')"

new_fixture no-provenance
rm -- "$leg/provenance.json"
run_evaluate --proof demo
check "an artifact without provenance.json is refused" "$(refuses 'provenance.json' 'cannot read provenance')"

for field in head run_id run_attempt leg; do
  new_fixture "wrong-$field"
  case "$field" in
    head) recorded=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb; expected="$head" ;;
    run_id) recorded=10; expected=9 ;;
    run_attempt) recorded=3; expected=2 ;;
    leg) recorded=2; expected=1 ;;
  esac
  change_json "$leg/provenance.json" '.[$field] = $recorded' --arg field "$field" --arg recorded "$recorded"
  run_evaluate --proof demo
  check "provenance with another $field is refused with the field and both values" \
    "$(refuses "provenance $field is '$recorded', expected '$expected'")"
done

new_fixture empty-head
run_evaluate --proof demo --head ''
check "evaluate refuses a caller's empty expected head" "$(refuses 'caller left the expected head empty')"

new_fixture missing-artifact
rm -rf -- "$leg"
run_evaluate --proof demo
check "a planned leg without an artifact is refused" "$(refuses 'planned leg 1' 'no bazel-bep-demo-demo-1 artifact')"

new_fixture mismatched-targets
printf '//go:go_test\n' > "$leg/targets.txt"
run_evaluate --proof demo
check "targets.txt differing from the selector plan is refused" "$(refuses 'targets.txt differs' "selector's planned targets")"

new_fixture unsuccessful-producer
run_evaluate --proof demo --result failure
check "a producing job result other than success is refused" "$(refuses 'producing job ended failure, not success')"

new_fixture invalid-schema
change_json "$fixture/proofs.json" '.schema = 2'
run_results plan --proof demo
check "declarations with a schema other than 1 fail and name their file" \
  "$(refuses "$fixture/proofs.json" 'schema must be 1')"

new_fixture repeated-declared-case
change_json "$fixture/proofs.json" '.proofs.demo.targets["//go:go_test"] += ["TestOne"]'
run_results plan --proof demo
check "declarations repeating a case fail and name their file" \
  "$(refuses "$fixture/proofs.json" 'cases must not repeat')"

new_fixture nonexplicit-target
change_json "$fixture/proofs.json" '.proofs.demo.targets = {"//go/...": ["TestOne"]}'
run_results plan --proof demo
check "declarations with a nonexplicit target label fail and name their file" \
  "$(refuses "$fixture/proofs.json" 'explicit main-repository target labels')"

new_fixture nonboolean-refuse-reused
change_json "$fixture/proofs.json" '.proofs.demo.refuse_reused = "yes"'
run_results plan --proof demo
check "declarations with a refuse_reused other than a boolean fail and name their file" \
  "$(refuses "$fixture/proofs.json" 'refuse_reused must be a boolean')"

new_fixture assigned-require-test-env
change_json "$fixture/proofs.json" '.proofs.demo.require_test_env = ["LEGION_TEST_PG_DSN=postgres://x"]'
run_results plan --proof demo
check "declarations requiring a variable by an assignment fail and name their file" \
  "$(refuses "$fixture/proofs.json" 'require_test_env must be a list of nonempty variable names')"

new_fixture refused-and-required
change_json "$fixture/proofs.json" '.proofs.demo.require_test_env = ["PRODUCTION_RENDER_OUT"]'
run_results plan --proof demo
check "declarations that both refuse and require one variable fail and name it" \
  "$(refuses "$fixture/proofs.json" 'both refused and required: PRODUCTION_RENDER_OUT')"

new_fixture unknown-proof
run_results plan --proof no-such-proof
check "an unknown proof fails and names its id and declarations file" \
  "$(refuses "$fixture/proofs.json" "unknown proof id 'no-such-proof'")"

new_fixture committed-declarations
run_results plan --proof component-inputs --proofs "$root/.github/ci/stable-proofs.json"
check "the committed component-inputs declaration loads and its unselected unit is absent" \
  "$(result_is absent 0 '(.unit | type == "string" and length > 0) and
    .planned_legs == [] and any(.reasons[]; contains("was not selected"))')"

new_fixture generic-unit
run_evaluate --unit demo/demo --proofs "$fixture/does-not-exist.json"
check "a generic --unit aggregate reads no declarations and is proven with a nonexistent --proofs file" \
  "$(result_is proven 0 '.unit == "demo/demo" and .assertions == {}')"

# admit-fixed-trace, from the committed declarations: a daemon-go/legs leg whose admit_test
# executed with LEGION_TEST_PG_DSN named alone on the canonical command line and held by the
# Bazel client, as .bazelrc's ci config and daemon-go-legs give it, beside a neighbour target a
# remote cache served.
admit=//packages/daemon/internal/admit:admit_test
neighbour=//packages/daemon/internal/plan:plan_test
fixed=TestTheSimulatorStartsAndReleasesAsTheDaemonOnAFixedTrace
python3 - "$work/fixed" "$head" "$root/.github/ci/stable-proofs.json" "$admit" "$neighbour" "$fixed" <<'PY'
import json
from pathlib import Path
import shutil
import sys

root, head, declarations, admit, neighbour, fixed = Path(sys.argv[1]), *sys.argv[2:]
root.mkdir()
shutil.copyfile(declarations, root / "proofs.json")


def write_json(path, value):
    path.write_text(json.dumps(value) + "\n")


write_json(root / "changes.json", {
    "result": "success", "outputs": {"bazel_units": json.dumps({"daemon-go": {"legs": [1]}})},
})
reached = root / "reached" / "daemon-go"
reached.mkdir(parents=True)
targets = f"{admit}\n{neighbour}\n"
(reached / "legs.1.txt").write_text(targets)
leg = root / "evidence" / "bazel-bep-daemon-go-legs-1"
leg.mkdir(parents=True)
(leg / "targets.txt").write_text(targets)
write_json(leg / "provenance.json", {
    "schema": 1, "kind": "bazel-leg", "job": "daemon-go", "unit": "legs", "leg": "1",
    "head": head, "run_id": "9", "run_attempt": "2",
})
events = [
    {"id": {"started": {}}, "started": {"command": "test"}},
    {"id": {"unstructuredCommandLine": {}}, "unstructuredCommandLine": {"args": [
        "test", "--config=ci", "--client_env=PATH=/usr/bin",
        "--client_env=LEGION_TEST_PG_DSN=postgres://postgres:ci@localhost:5432/postgres?sslmode=disable",
    ]}},
    {"id": {"structuredCommandLine": {}}, "structuredCommandLine": {
        "commandLineLabel": "canonical", "sections": [{"optionList": {"option": [
            {"optionName": "test_env", "optionValue": "LEGION_TEST_PG_DSN"},
            {"optionName": "test_timeout", "optionValue": "900"},
        ]}}],
    }},
]
for label, cases, execution in (
    (admit, (fixed, "TestAdmitsTheTopIssue"), {"executionInfo": {"strategy": "local"}}),
    (neighbour, ("TestPlanReads",), {"executionInfo": {"strategy": "remote cache hit", "cachedRemotely": True}}),
):
    package, _, name = label.removeprefix("//").partition(":")
    xml = leg / "testlogs" / package / name / "test.xml"
    xml.parent.mkdir(parents=True)
    xml.write_text('<testsuites><testsuite name="fixture">'
                   + "".join(f'<testcase name="{case}"/>' for case in cases)
                   + "</testsuite></testsuites>\n")
    events.append({"id": {"testResult": {"label": label}}, "testResult": {
        "status": "PASSED", "testActionOutput": [{"name": "test.xml", "uri": xml.as_uri()}], **execution,
    }})
    events.append({"id": {"testSummary": {"label": label}}, "testSummary": {
        "overallStatus": "PASSED", "totalRunCount": 1,
    }})
events.append({"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": 0}}, "lastMessage": True})
(leg / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
PY

new_fixed_fixture() {
  fixture="$work/$1"
  cp -R "$work/fixed" "$fixture"
  leg="$fixture/evidence/bazel-bep-daemon-go-legs-1"
  xml="$leg/testlogs/packages/daemon/internal/admit/admit_test/test.xml"
}

client_env_without_dsn() {
  change_json "$leg/bep.json" '
    if .unstructuredCommandLine then
      .unstructuredCommandLine.args |= map(select(startswith("--client_env=LEGION_TEST_PG_DSN=") | not))
    else . end'
}

new_fixed_fixture fixed-planned
run_results plan --proof admit-fixed-trace
check "admit-fixed-trace is planned under its check name and unit, and names its leg artifact" \
  "$([[ $(result_is planned 0 '.name == "daemon-go / unit daemon-go/admit-fixed-trace" and
      .unit == "daemon-go/legs" and .planned_legs == [1]') == true ]] &&
    [[ $(< "$fixture/github-output") == *$'\nartifact-name=bazel-bep-daemon-go-legs-1\n'* ]] && echo true || echo false)"

new_fixed_fixture fixed-proven
run_evaluate --proof admit-fixed-trace
check "admit_test executed on the test Postgres and passing the fixed-trace case is proven beside a reused neighbour" \
  "$(result_is proven 0 ".assertions == {\"$admit\": [\"$fixed\"]} and
    any(.legs[\"1\"].results[]; .id.label == \"$neighbour\" and .execution == \"reused-remote\")")"

new_fixed_fixture fixed-unselected-target
printf '%s\n' "$neighbour" > "$fixture/reached/daemon-go/legs.1.txt"
run_results plan --proof admit-fixed-trace
check "a plan that does not select admit_test is absent and names it" \
  "$(result_is absent 0 "any(.reasons[]; contains(\"$admit\"))")"
run_evaluate --proof admit-fixed-trace
check "an evaluation of a plan without admit_test is absent and never proven" "$(result_is absent 1 true)"

new_fixed_fixture fixed-whole-subtracted
printf 'whole\n//packages/daemon/...\n-//packages/daemon/internal/admit:all\n' > "$fixture/reached/daemon-go/legs.1.txt"
run_results plan --proof admit-fixed-trace
check "a whole leg whose patterns subtract admit_test's package is absent" \
  "$(result_is absent 0 "any(.reasons[]; contains(\"$admit\"))")"

new_fixed_fixture fixed-whole
printf 'whole\n//packages/daemon/...\n' > "$fixture/reached/daemon-go/legs.1.txt"
run_results plan --proof admit-fixed-trace
check "the same whole leg without the subtraction plans the proof" "$(result_is planned 0 true)"

new_fixed_fixture fixed-unit-unselected
change_json "$fixture/changes.json" '.outputs.bazel_units = ({"daemon-go": {"race": [1]}} | tojson)'
run_results plan --proof admit-fixed-trace
check "a run that selected no daemon-go/legs unit is absent" \
  "$(result_is absent 0 'any(.reasons[]; contains("daemon-go/legs was not selected"))')"

for outcome in skipped failure missing; do
  new_fixed_fixture "fixed-case-$outcome"
  python3 - "$xml" "$outcome" "$fixed" <<'PY'
from pathlib import Path
import sys
import xml.etree.ElementTree as ET

path, outcome, name = Path(sys.argv[1]), sys.argv[2], sys.argv[3]
tree = ET.parse(path)
suite = tree.getroot().find("testsuite")
case = suite.find(f"testcase[@name='{name}']")
if outcome == "missing":
    suite.remove(case)
else:
    ET.SubElement(case, outcome)
tree.write(path)
PY
  run_evaluate --proof admit-fixed-trace
  check "the fixed-trace case reported $outcome is refused with its target, case and declarations" \
    "$(refuses "$admit" "$fixed" "$fixture/proofs.json proof 'admit-fixed-trace'")"
done

new_fixed_fixture fixed-failed-leg
change_json "$leg/bep.json" '
  if .id.testResult.label == $admit then .testResult.status = "FAILED"
  elif .id.testSummary.label == $admit then .testSummary.overallStatus = "FAILED"
  else . end' --arg admit "$admit"
run_evaluate --proof admit-fixed-trace
check "a leg whose admit_test failed is refused" "$(refuses "$admit" 'terminal summary is not PASSED')"

new_fixed_fixture fixed-producer-failed
run_evaluate --proof admit-fixed-trace --result failure
check "a daemon-go-legs job that did not succeed is refused" \
  "$(refuses "daemon-go/legs's producing job ended failure, not success")"

for cache in local remote; do
  new_fixed_fixture "fixed-reused-$cache"
  if [[ "$cache" == local ]]; then
    change_json "$leg/bep.json" 'if .id.testResult.label == $admit then .testResult.cachedLocally = true else . end' \
      --arg admit "$admit"
  else
    change_json "$leg/bep.json" '
      if .id.testResult.label == $admit then .testResult.executionInfo.cachedRemotely = true else . end' \
      --arg admit "$admit"
  fi
  run_evaluate --proof admit-fixed-trace
  check "admit_test served by a $cache cache is refused under refuse_reused" \
    "$(refuses "$admit" "its result is reused-$cache" 'refuses a result this invocation did not execute')"
done

for field in run_attempt run_id; do
  new_fixed_fixture "fixed-other-$field"
  case "$field" in
    run_attempt) recorded=1; expected=2; other="an earlier attempt of this run" ;;
    run_id) recorded=8; expected=9; other="another run" ;;
  esac
  change_json "$leg/provenance.json" '.[$field] = $recorded' --arg field "$field" --arg recorded "$recorded"
  run_evaluate --proof admit-fixed-trace
  check "a daemon-go/legs leg of $other is refused by its provenance" \
    "$(refuses "daemon-go/legs leg 1" "provenance $field is '$recorded', expected '$expected'")"
done

new_fixed_fixture fixed-no-own-run
run_evaluate --proof admit-fixed-trace --run-id '' --run-attempt ''
check "an evaluation that knows no run of its own is refused" "$(refuses 'caller left the expected run id empty')"

new_fixed_fixture fixed-missing-artifact
rm -rf -- "$leg"
run_evaluate --proof admit-fixed-trace
check "a planned daemon-go/legs leg without an artifact is refused" \
  "$(refuses 'planned leg 1' 'no bazel-bep-daemon-go-legs-1 artifact')"

new_fixed_fixture fixed-truncated
change_json "$leg/bep.json" 'select(.lastMessage != true)'
run_evaluate --proof admit-fixed-trace
check "a truncated build-event stream is refused" "$(refuses 'the BEP stream has no terminal lastMessage')"

new_fixed_fixture fixed-no-test-env
command_options '[{"optionName":"test_timeout","optionValue":"900"}]'
run_evaluate --proof admit-fixed-trace
check "a leg whose tests got no --test_env LEGION_TEST_PG_DSN is refused" \
  "$(refuses 'sets no required --test_env LEGION_TEST_PG_DSN')"

new_fixed_fixture fixed-no-client-value
client_env_without_dsn
run_evaluate --proof admit-fixed-trace
check "--test_env LEGION_TEST_PG_DSN by name where the client held none is refused" \
  "$(refuses 'required --test_env LEGION_TEST_PG_DSN by name' 'holds no nonempty LEGION_TEST_PG_DSN')"

new_fixed_fixture fixed-empty-client-value
client_env_without_dsn
change_json "$leg/bep.json" '
  if .unstructuredCommandLine then .unstructuredCommandLine.args += ["--client_env=LEGION_TEST_PG_DSN="] else . end'
run_evaluate --proof admit-fixed-trace
check "--test_env LEGION_TEST_PG_DSN by name where the client held it empty is refused" \
  "$(refuses 'required --test_env LEGION_TEST_PG_DSN by name' 'holds no nonempty LEGION_TEST_PG_DSN')"

new_fixed_fixture fixed-last-test-env-empty
command_options '[{"optionName":"test_env","optionValue":"LEGION_TEST_PG_DSN"},
                  {"optionName":"test_env","optionValue":"LEGION_TEST_PG_DSN="}]'
run_evaluate --proof admit-fixed-trace
check "a last --test_env that sets LEGION_TEST_PG_DSN empty is refused" \
  "$(refuses "last --test_env LEGION_TEST_PG_DSN sets it empty")"

new_fixed_fixture fixed-command-line-value
client_env_without_dsn
command_options '[{"optionName":"test_env","optionValue":"LEGION_TEST_PG_DSN="},
                  {"optionName":"test_env","optionValue":"LEGION_TEST_PG_DSN=postgres://localhost/postgres"}]'
run_evaluate --proof admit-fixed-trace
check "a last --test_env giving LEGION_TEST_PG_DSN its own value is proven without the client's" "$(result_is proven 0 true)"

new_fixed_fixture fixed-no-unstructured-command-line
change_json "$leg/bep.json" 'select(has("unstructuredCommandLine") | not)'
run_evaluate --proof admit-fixed-trace
check "a leg with no unstructured command line to read the client's environment from is refused" \
  "$(refuses 'no unique unstructured Bazel command line')"

summary "ci_unit_results.py declared proofs and generic unit aggregates"
