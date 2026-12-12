#!/usr/bin/env bash
# Tests ci_unit_results.py's declared proofs and generic unit aggregate through their CLI.
# Each case copies one configured plan and leg artifact, then changes its declarations, plan,
# native reports, command line or invocation identity to check the JSON verdict, exit status and
# refusal. The admit-fixed-trace cases copy a second plan and artifact, a daemon-go/legs leg, and
# read the committed declarations, so they also hold that proof's declared target, case and policy.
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
  entry=demo-1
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

# plan_labels <label>...: the requested labels of the fixture's leg entry, bound to its group by
# digest and count.
plan_labels() {
  local labels_file="$fixture/plan/configured-plan-labels/$entry.txt" digest
  printf '%s\n' "$@" > "$labels_file"
  digest=$(sha256sum -- "$labels_file")
  change_plan '(.entries[] | select(.entry == $entry) | .groups[0]) |= (.labels_sha256 = $digest | .count = $count)' \
    --arg entry "$entry" --arg digest "${digest%% *}" --argjson count "$#"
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

new_fixture reuse-without-policy
change_json "$leg/bep.json" '
  if .id.testResult.label == "//go:go_test" then .testResult.executionInfo.cachedRemotely = true else . end'
run_evaluate --proof demo
check "a proof declaring neither refuse_reused nor require_test_env counts a reused result and needs no variable" \
  "$(result_is proven 0 'any(.legs["1"].results[]; .id.label == "//go:go_test" and .execution == "reused-remote")')"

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

# admit-fixed-trace, from the committed declarations: a configured plan of daemon-go/legs made at
# attempt 1 that admits leg 2 alone, as the pull-request placement admits it, and that leg's
# artifact, run at attempt 2, the evaluator's current attempt. Its admit_test executed with
# LEGION_TEST_PG_DSN named alone on the canonical command line and held by the Bazel client, as
# .bazelrc's ci config and daemon-go-legs give it, beside a neighbour target a remote cache served.
admit=//packages/daemon/internal/admit:admit_test
neighbour=//packages/daemon/internal/plan:plan_test
fixed=TestTheSimulatorStartsAndReleasesAsTheDaemonOnAFixedTrace
python3 - "$work/fixed" "$head" "$root/.github/ci/stable-proofs.json" "$admit" "$neighbour" "$fixed" <<'PY'
import hashlib
import json
from pathlib import Path
import shutil
import sys

root, head, declarations, admit, neighbour, fixed = Path(sys.argv[1]), *sys.argv[2:]
root.mkdir()
shutil.copyfile(declarations, root / "proofs.json")


def write_json(path, value):
    path.write_text(json.dumps(value) + "\n")


workflow = ".github/workflows/ci-job-daemon-go.yaml"
plan_dir = root / "plan"
(plan_dir / "configured-plan-labels").mkdir(parents=True)
targets = f"{admit}\n{neighbour}\n"


def entry(leg, body):
    name = f"daemon-go-legs-{leg}"
    relative = f"configured-plan-labels/{name}.txt"
    (plan_dir / relative).write_text(body)
    return {
        "entry": name, "caller": "daemon-go", "unit": "legs", "leg": leg, "architecture": "x86-64",
        "workflow": workflow, "job": "daemon-go-legs", "matrix": {"leg": leg},
        "deadline_minutes": 88, "selected": bool(body),
        "groups": [{
            "configuration": "daemon-go-legs", "execution": "bazel", "command": "test",
            "startup_flags": [],
            "flags": ["--test_timeout=900", "--test_env=LEGION_RUN_FUZZ_ITERS", "--test_env=LEGION_E2E_PG_DSN"],
            "labels_file": relative, "labels_sha256": hashlib.sha256(body.encode()).hexdigest(),
            "count": len(body.split()),
        }],
    }


write_json(plan_dir / "configured-plan.json", {
    "schema": 1, "selection_complete": True, "head": head, "event": "pull_request",
    "profile": "pull-request", "run_id": "9", "run_attempt": "1", "ci_base_sha": "b" * 40,
    "registry_mode": "head",
    "entries": [entry(1, ""), entry(2, targets), entry(3, "")],
    "outputs": {"planner_failed": "false", "held_back": "{}"},
    "requested": {"daemon-go": {"legs": [2]}},
})
leg = root / "evidence" / "bazel-bep-daemon-go-legs-2"
leg.mkdir(parents=True)
(leg / "targets.txt").write_text(targets)
write_json(leg / "invocation.json", {
    "head": head, "run_id": "9", "plan_run_attempt": "1", "run_attempt": "2",
    "plan_sha256": hashlib.sha256((plan_dir / "configured-plan.json").read_bytes()).hexdigest(),
    "workflow": workflow, "entry": "daemon-go-legs-2", "configuration": "daemon-go-legs",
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
  plan="$fixture/plan/configured-plan.json"
  entry=daemon-go-legs-2
  leg="$fixture/evidence/bazel-bep-daemon-go-legs-2"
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
check "admit-fixed-trace is planned under its check name and unit, and names its admitted leg's artifact" \
  "$([[ $(result_is planned 0 '.name == "daemon-go / unit daemon-go/admit-fixed-trace" and
      .unit == "daemon-go/legs" and .planned_legs == [2]') == true ]] &&
    [[ $(< "$fixture/github-output") == *$'\nartifact-name=bazel-bep-daemon-go-legs-2\n'* ]] && echo true || echo false)"

new_fixed_fixture fixed-proven
run_evaluate --proof admit-fixed-trace
check "admit_test executed on the test Postgres and passing the fixed-trace case is proven beside a reused neighbour" \
  "$(result_is proven 0 ".assertions == {\"$admit\": [\"$fixed\"]} and .legs[\"2\"].run_attempt == \"2\" and
    any(.legs[\"2\"].results[]; .id.label == \"$neighbour\" and .execution == \"reused-remote\")")"

new_fixed_fixture fixed-unselected-target
plan_labels "$neighbour"
run_results plan --proof admit-fixed-trace
check "a pull-request plan whose daemon-go/legs legs do not request admit_test is absent and names it" \
  "$(result_is absent 0 "any(.reasons[]; contains(\"$admit\"))")"
run_evaluate --proof admit-fixed-trace
check "an evaluation of a plan without admit_test is absent and never proven" "$(result_is absent 1 true)"

new_fixed_fixture fixed-full-plan-missing-target
plan_labels "$neighbour"
change_plan '.profile = "full"'
run_results plan --proof admit-fixed-trace
check "a full plan whose daemon-go/legs legs do not request admit_test is refused with it and the declarations" \
  "$(refuses 'full required population omits' "$admit" "$fixture/proofs.json proof 'admit-fixed-trace'")"

new_fixed_fixture fixed-unit-unselected
change_plan '(.entries[] | select(.entry == "daemon-go-legs-2")).selected = false | .requested = {}'
run_results plan --proof admit-fixed-trace
check "a plan that selected no daemon-go/legs leg is absent" \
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

# The leg's invocation.json decides whose evidence it is: this head's and this run's plan, at an
# attempt from the plan's to the current one.
for field in head run_id; do
  new_fixed_fixture "fixed-other-$field"
  case "$field" in
    head) recorded=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb; other="another head" ;;
    run_id) recorded=8; other="another run" ;;
  esac
  change_json "$leg/invocation.json" '.[$field] = $recorded' --arg field "$field" --arg recorded "$recorded"
  run_evaluate --proof admit-fixed-trace
  check "a daemon-go/legs leg of $other is refused by its invocation.json" \
    "$(refuses 'bazel-bep-daemon-go-legs-2' 'belongs to another run, head, plan, workflow or configuration')"
done

new_fixed_fixture fixed-later-attempt
change_json "$leg/invocation.json" '.run_attempt = "3"'
run_evaluate --proof admit-fixed-trace
check "a daemon-go/legs leg of an attempt later than the current one is refused" \
  "$(refuses 'invocation run_attempt 3 is outside plan attempt 1..2')"

new_fixed_fixture fixed-kept-attempt
change_json "$leg/invocation.json" '.run_attempt = "1"'
run_evaluate --proof admit-fixed-trace
check "a daemon-go/legs leg kept from the plan's attempt through a re-run of failed jobs is proven" \
  "$(result_is proven 0 ".legs[\"2\"].run_attempt == \"1\" and .assertions == {\"$admit\": [\"$fixed\"]}")"

new_fixed_fixture fixed-no-own-run
run_evaluate --proof admit-fixed-trace --run-id ''
check "an evaluation that knows no run of its own is refused" \
  "$(refuses "$fixture/plan/configured-plan.json" 'wrong-run')"

new_fixed_fixture fixed-missing-artifact
rm -rf -- "$leg"
run_evaluate --proof admit-fixed-trace
check "a planned daemon-go/legs leg without an artifact is refused" \
  "$(refuses 'planned leg 2' 'no bazel-bep-daemon-go-legs-2 artifact')"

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
