#!/usr/bin/env bash
# Tests ci_unit_results.py's declared proofs and generic unit aggregate through their CLI.
# Each case copies one configured plan and leg artifact, then changes its declarations, plan,
# native reports, command line or invocation identity to check the JSON verdict, exit status and
# refusal. Fixtures and outputs stay under $TMPDIR; no case runs Bazel or reaches the network.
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
# removes only the required row. The configured plan was made at attempt 1 and the leg ran at
# attempt 2, the evaluator's current attempt; the plan also lists the committed component proof's
# unit, not selected.
python3 - "$work/base" "$head" <<'PY'
import hashlib
import json
from pathlib import Path
import sys

root, head = Path(sys.argv[1]), sys.argv[2]
root.mkdir()


def write_json(path, value):
    path.write_text(json.dumps(value) + "\n")


write_json(root / "proofs.json", {"schema": 1, "proofs": {"demo": {
    "name": "demo / unit demo/demo", "unit": "demo/demo",
    "refuse_name_filters": True, "refuse_test_env": ["PRODUCTION_RENDER_OUT"],
    "targets": {"//go:go_test": ["TestOne", "TestOne/sub_case"],
                "//web:web_test": ["rows.e2e.ts > a row > works"]},
}}})
plan_dir = root / "plan"
(plan_dir / "configured-plan-labels").mkdir(parents=True)
targets = "//go:go_test\n//web:web_test\n"


def entry(name, caller, unit, selected, body):
    relative = f"configured-plan-labels/{name}.txt"
    (plan_dir / relative).write_text(body)
    return {
        "entry": name, "caller": caller, "unit": unit, "leg": 1, "architecture": "amd64",
        "workflow": f".github/workflows/{caller}.yaml", "job": caller, "matrix": {},
        "deadline_minutes": 10, "selected": selected,
        "groups": [{
            "configuration": caller, "execution": "bazel", "command": "test",
            "startup_flags": [], "flags": [], "labels_file": relative,
            "labels_sha256": hashlib.sha256(body.encode()).hexdigest(), "count": len(body.split()),
        }],
    }


write_json(plan_dir / "configured-plan.json", {
    "schema": 1, "selection_complete": True, "head": head, "event": "pull_request",
    "profile": "pull-request", "run_id": "9", "run_attempt": "1", "ci_base_sha": "b" * 40,
    "registry_mode": "head",
    "entries": [
        entry("demo-1", "demo", "demo", True, targets),
        entry("envoy-infra-build-1", "envoy-infra-build", "envoy-infra-build", False,
              "//packages/envoy/infra/gcp:gcp_test\n//packages/envoy/infra/provider:provider_test\n"),
    ],
    "outputs": {"planner_failed": "false", "held_back": "{}"},
    "requested": {"demo": {"demo": [1]}},
})
leg = root / "evidence" / "bazel-bep-demo-demo-1"
go = leg / "testlogs" / "go" / "go_test"
web = leg / "testlogs" / "web" / "web_test" / "test.outputs"
go.mkdir(parents=True)
web.mkdir(parents=True)
(leg / "targets.txt").write_text(targets)
write_json(leg / "invocation.json", {
    "head": head, "run_id": "9", "plan_run_attempt": "1", "run_attempt": "2",
    "plan_sha256": hashlib.sha256((plan_dir / "configured-plan.json").read_bytes()).hexdigest(),
    "workflow": ".github/workflows/demo.yaml", "entry": "demo-1", "configuration": "demo",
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
  plan="$fixture/plan/configured-plan.json"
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

# The leg's invocation names its plan by digest, so a case that changes the plan names the changed
# plan again: the change the case makes stays the only difference.
change_plan() {
  local query="$1" digest
  shift
  change_json "$plan" "$query" "$@"
  digest=$(sha256sum -- "$plan")
  change_json "$leg/invocation.json" '.plan_sha256 = $digest' --arg digest "${digest%% *}"
}

# plan_labels <label>...: the demo leg's requested labels, bound to its group by digest and count.
plan_labels() {
  local labels_file="$fixture/plan/configured-plan-labels/demo-1.txt" digest
  printf '%s\n' "$@" > "$labels_file"
  digest=$(sha256sum -- "$labels_file")
  change_plan '(.entries[] | select(.entry == "demo-1") | .groups[0]) |= (.labels_sha256 = $digest | .count = $count)' \
    --arg digest "${digest%% *}" --argjson count "$#"
}

run_results() {
  local mode="$1"
  shift
  status=0
  out=$(GITHUB_STEP_SUMMARY="$fixture/step-summary.md" python3 "$root/.github/scripts/ci_unit_results.py" "$mode" \
    --plan "$plan" --head "$head" --run-id 9 --run-attempt 2 \
    --proofs "$fixture/proofs.json" --github-output "$fixture/github-output" \
    "$@" 2> "$fixture/stderr") || status=$?
}

run_evaluate() {
  run_results evaluate --evidence "$fixture/evidence" --result success "$@"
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
plan_labels //go:go_test
run_results plan --proof demo
check "a proof missing a required target from a pull-request plan is absent" \
  "$(result_is absent 0 'any(.reasons[]; contains("//web:web_test"))')"

new_fixture full-plan-missing-target
plan_labels //go:go_test
change_plan '.profile = "full"'
run_results plan --proof demo
check "a proof missing a required target from a full plan is refused with the target and declarations" \
  "$(refuses 'full required population omits' '//web:web_test' "$fixture/proofs.json")"

new_fixture planner-failed
change_plan '.outputs.planner_failed = "true" | .placement_error = "placement reader refused the projection"'
run_evaluate --proof demo
check "a plan whose planner failed is refused" "$(refuses 'planner_failed is not false')"

new_fixture proven
run_evaluate --proof demo
check "complete native evidence is proven and records each leg's attempts and every required case" \
  "$(result_is proven 0 '.plan_run_attempt == "1" and .legs["1"].plan_run_attempt == "1"
    and .legs["1"].run_attempt == "2" and .legs["1"].workflow == ".github/workflows/demo.yaml"
    and .assertions == {
      "//go:go_test": ["TestOne", "TestOne/sub_case"],
      "//web:web_test": ["rows.e2e.ts > a row > works"]}')"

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
# The plan requests both required targets and targets.txt names both, but the leg's BEP holds only
# the Go target's results.
change_json "$leg/bep.json" 'select((.id.testResult.label // .id.testSummary.label // "") != "//web:web_test")'
run_evaluate --proof demo
check "a required target planned but omitted from execution is refused" \
  "$(refuses 'bazel-bep-demo-demo-1' 'selected targets and terminal test evidence differ')"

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

new_fixture no-invocation
rm -- "$leg/invocation.json"
run_evaluate --proof demo
check "an artifact without invocation.json is refused" "$(refuses 'FileNotFoundError' 'invocation.json')"

for field in head run_id plan_run_attempt plan_sha256 workflow entry configuration; do
  new_fixture "other-$field"
  case "$field" in
    head) recorded=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb ;;
    run_id) recorded=10 ;;
    plan_run_attempt) recorded=2 ;;
    plan_sha256) recorded=0000000000000000000000000000000000000000000000000000000000000000 ;;
    workflow) recorded=.github/workflows/other.yaml ;;
    entry) recorded=demo-2 ;;
    configuration) recorded=other ;;
  esac
  change_json "$leg/invocation.json" '.[$field] = $recorded' --arg field "$field" --arg recorded "$recorded"
  run_evaluate --proof demo
  check "an invocation.json naming another $field is refused" \
    "$(refuses 'bazel-bep-demo-demo-1' 'belongs to another run, head, plan, workflow or configuration')"
done

new_fixture later-attempt
change_json "$leg/invocation.json" '.run_attempt = "3"'
run_evaluate --proof demo
check "an invocation attempt later than the current attempt is refused" \
  "$(refuses 'invocation run_attempt 3 is outside plan attempt 1..2')"

new_fixture earlier-attempt
change_json "$leg/invocation.json" '.run_attempt = "1"'
run_evaluate --proof demo
check "a passing leg from an earlier attempt of the plan's run is proven with its own attempt" \
  "$(result_is proven 0 '.plan_run_attempt == "1" and .legs["1"].run_attempt == "1"')"

new_fixture empty-head
run_evaluate --proof demo --head ''
check "an empty --head is refused by the configured plan's head check" \
  "$(refuses "$fixture/plan/configured-plan.json" 'wrong-head')"

new_fixture missing-artifact
rm -rf -- "$leg"
run_evaluate --proof demo
check "a planned leg without an artifact is refused" "$(refuses 'planned leg 1' 'no bazel-bep-demo-demo-1 artifact')"

new_fixture mismatched-targets
printf '//go:go_test\n' > "$leg/targets.txt"
run_evaluate --proof demo
check "targets.txt differing from the configured plan is refused" \
  "$(refuses 'targets.txt differs' 'configured requested targets')"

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

summary "ci_unit_results.py declared proofs and generic unit aggregates"
