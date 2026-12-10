#!/usr/bin/env bash
# Tests for ci_unit_results.py's named proofs, as the job that runs one sees each result: the plan
# step's state (planned runs the proof's job, absent skips it), and the evaluation's state, exit
# status and reasons (proven exits 0, refused exits 1 and names why).
#
# admit-fixed-trace: a leg whose admit_test executed in this run and attempt, with the test
# Postgres in its tests' environment, and reported the fixed-trace case passed is proven, while a
# reused result of another target in the same leg still counts. A plan that does not select
# admit_test is absent. A case missing from test.xml, skipped or failed, a reused result of
# admit_test, a leg of another run or attempt, a missing or truncated leg artifact, a leg whose
# tests got no LEGION_TEST_PG_DSN and a producing job that did not succeed are refused.
# component-inputs: one proven run, with a reused result as that proof counts one, and one run
# refused for its test-name filter, so the code the two proofs share keeps that proof's behaviour.
#
# Each leg artifact is written here in the layout .github/actions/bazel-test uploads (targets.txt,
# bep.json and each target's testlogs/<package>/<name>/test.xml), with the build-event fields of
# Bazel 8.9.0 the evaluator reads (tools/bazelci/testdata holds streams Bazel itself wrote). The
# harness runs no Bazel and reaches no network. Everything is written under $TMPDIR (mktemp -d
# honours it).
#
# Run from anywhere: .github/scripts/ci-unit-results.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
evaluator="$script_dir/ci_unit_results.py"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# Each case names its own run and attempt; the step's own, and its summary file, stay out.
unset GITHUB_RUN_ID GITHUB_RUN_ATTEMPT GITHUB_STEP_SUMMARY
export PYTHONDONTWRITEBYTECODE=1

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# fixture.py answer <dir> <units> <legs>: the selector's answer, changes.json and bazel-reached,
# for <units> ({job: {unit: [leg, ...]}}) with each leg's file body in <legs> ({"job/unit.leg":
# [line, ...]}). fixture.py leg <folder> <spec>: one leg artifact. <spec> holds targets (the lines
# of targets.txt); results ({label: {status, execution, cases}}, where execution is executed,
# local or remote and each case is passed, skipped or failed); client_env, the Bazel client's
# environment; options, the canonical command line's [name, value] pairs; and truncated, a stream
# that ends before its lastMessage.
cat > "$work/fixture.py" <<'PY'
import json
import sys
from pathlib import Path
from xml.sax.saxutils import quoteattr


def answer(directory, units, legs):
    directory.mkdir(parents=True)
    changes = {"result": "success", "outputs": {"selector_failed": "false", "bazel_units": json.dumps(units)}}
    (directory / "changes.json").write_text(json.dumps(changes))
    for name, body in legs.items():
        path = directory / "reached" / f"{name}.txt"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("".join(line + "\n" for line in body))


def test_xml(cases):
    rows = []
    for name, outcome in cases.items():
        inner = {"passed": "", "skipped": '<skipped message="skipped"></skipped>',
                 "failed": '<failure message="Failed" type="">failed</failure>'}[outcome]
        rows.append(f'<testcase classname="fixture" name={quoteattr(name)} time="0.1">{inner}</testcase>')
    return f'<testsuites><testsuite name="fixture" tests="{len(rows)}">{"".join(rows)}</testsuite></testsuites>\n'


def leg(folder, spec):
    folder.mkdir(parents=True)
    (folder / "targets.txt").write_text("".join(label + "\n" for label in spec["targets"]))
    configuration = {"id": "fixture"}
    events = [
        ({"unstructuredCommandLine": {}}, {"unstructuredCommandLine": {"args": [
            "test", "--config=ci", *(f"--client_env={k}={v}" for k, v in spec["client_env"].items())]}}),
        ({"structuredCommandLine": {"commandLineLabel": "canonical"}}, {"structuredCommandLine": {
            "commandLineLabel": "canonical",
            "sections": [{"sectionLabel": "command", "chunkList": {"chunk": ["test"]}},
                         {"sectionLabel": "command options", "optionList": {"option": [
                             {"optionName": name, "optionValue": value} for name, value in spec["options"]]}}]}}),
    ]
    for label, result in spec["results"].items():
        package, _, name = label.removeprefix("//").partition(":")
        logs = f"file:///runner/_work/_temp/bazel/execroot/_main/bazel-out/k8-fastbuild/testlogs/{package}/{name}"
        xml = folder / "testlogs" / package / name / "test.xml"
        xml.parent.mkdir(parents=True)
        xml.write_text(test_xml(result["cases"]))
        body = {"status": result["status"],
                "testActionOutput": [{"name": "test.log", "uri": f"{logs}/test.log"},
                                     {"name": "test.xml", "uri": f"{logs}/test.xml"}]}
        if result["execution"] == "executed":
            body["executionInfo"] = {"strategy": "linux-sandbox"}
        if result["execution"] == "remote":
            body["executionInfo"] = {"strategy": "remote cache hit", "cachedRemotely": True}
        if result["execution"] == "local":
            body["cachedLocally"] = True
        events.append(({"testResult": {"label": label, "run": 1, "shard": 1, "attempt": 1, "configuration": configuration}},
                       {"testResult": body}))
        events.append(({"testSummary": {"label": label, "configuration": configuration}},
                       {"testSummary": {"overallStatus": result["status"], "totalRunCount": 1}}))
    last = {"buildToolLogs": {}}
    events.append(({"buildFinished": {}}, {"finished": {"exitCode": {"name": "SUCCESS"}}, "children": [last]}))
    started = {"id": {"started": {}}, "started": {"command": "test"}, "children": [identity for identity, _ in events]}
    stream = [started] + [{"id": identity, **body} for identity, body in events]
    if not spec.get("truncated"):
        stream.append({"id": last, "buildToolLogs": {}, "lastMessage": True})
    (folder / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in stream))


if sys.argv[1] == "answer":
    answer(Path(sys.argv[2]), json.loads(sys.argv[3]), json.loads(sys.argv[4]))
else:
    leg(Path(sys.argv[2]), json.loads(sys.argv[3]))
PY

admit=//packages/daemon/internal/admit:admit_test
plan_test=//packages/daemon/internal/plan:plan_test
fixed=TestTheSimulatorStartsAndReleasesAsTheDaemonOnAFixedTrace
cases_at='FIXED_TRACE_CASES in \.github/scripts/ci_unit_results\.py'
run_id=4711
attempt=2

# A daemon-go/legs leg that proves the fixed-trace case: admit_test executed in run 4711 attempt 2,
# the variable given by name with the client's value (as .bazelrc's ci config gives it), and a
# neighbour target served by a remote cache.
admit_leg=$(jq -nc --arg admit "$admit" --arg plan "$plan_test" --arg fixed "$fixed" --arg run "$run_id" --arg attempt "$attempt" '{
  targets: [$admit, $plan],
  results: {
    ($admit): {status: "PASSED", execution: "executed", cases: {($fixed): "passed", TestAdmitsTheTopIssue: "passed"}},
    ($plan): {status: "PASSED", execution: "remote", cases: {TestPlanReads: "passed"}}},
  client_env: {GITHUB_RUN_ID: $run, GITHUB_RUN_ATTEMPT: $attempt,
               LEGION_TEST_PG_DSN: "postgres://postgres:ci@localhost:5432/postgres?sslmode=disable"},
  options: [["test_env", "LEGION_TEST_PG_DSN"], ["test_timeout", "900"]]}')

# fixed_trace <name> <spec, or none for no leg artifact>: a run whose selector planned daemon-go/legs
# leg 1 with admit_test and its neighbour, and that leg's artifact.
fixed_trace() {
  local dir="$work/$1"
  python3 "$work/fixture.py" answer "$dir" '{"daemon-go": {"legs": [1]}}' \
    "$(jq -nc --arg admit "$admit" --arg plan "$plan_test" '{"daemon-go/legs.1": [$admit, $plan]}')"
  if [ "$2" != none ]; then
    python3 "$work/fixture.py" leg "$dir/evidence/bazel-bep-daemon-go-legs-1" "$2"
  fi
  case_dir=$dir
}

# plan_of <dir> <proof>: the plan step's run; evaluate <dir> <proof> [result] [run] [attempt]: the
# proof job's run, with GitHub's run identity in its environment, as the composite action gives it.
plan_of() {
  set +e
  out=$(python3 "$evaluator" plan --proof "$2" --changes "$1/changes.json" --reached "$1/reached" \
    --github-output "$1/plan-output" 2>&1)
  status=$?
  set -e
  read_result
  plan_output=$(cat "$1/plan-output" 2>/dev/null || true)
}
evaluate() {
  set +e
  out=$(GITHUB_RUN_ID=${4-$run_id} GITHUB_RUN_ATTEMPT=${5-$attempt} python3 "$evaluator" evaluate --proof "$2" \
    --changes "$1/changes.json" --reached "$1/reached" --evidence "$1/evidence" --result "${3:-success}" 2>&1)
  status=$?
  set -e
  read_result
}
# The result's state and reasons, or `unreadable` where the evaluator printed no result.
read_result() {
  state=$(jq -r .state <<<"$out" 2>/dev/null) || state=unreadable
  reasons=$(jq -r '.reasons[]' <<<"$out" 2>/dev/null) || reasons=""
}
proven() {
  check "proven" "$(is "$state" proven)"
  check "  exits 0" "$(is "$status" 0)"
}
# refused <regex>: refused, exit 1, and a reason that matches.
refused() {
  check "refused" "$(is "$state" refused)"
  check "  exits 1" "$(is "$status" 1)"
  check "  names why: $1" "$(contains "$reasons" "$1")"
}

echo "case: admit_test executed in this run and attempt on the test Postgres and passed the fixed-trace case"
fixed_trace proven "$admit_leg"
plan_of "$case_dir" admit-fixed-trace
check "the plan is planned, which runs the proof's job" "$(is "$state" planned)"
check "  and writes it for the job's if:" "$(contains "$plan_output" '^state=planned$')"
check "  with the one leg's artifact to download" "$(contains "$plan_output" '^artifact-name=bazel-bep-daemon-go-legs-1$')"
evaluate "$case_dir" admit-fixed-trace
proven
check "  its check is named for the proof" \
  "$(is "$(jq -r .name <<<"$out" 2>/dev/null)" 'daemon-go / unit daemon-go/admit-fixed-trace')"
check "  and its assertions list the fixed-trace case" \
  "$(is "$(jq -c --arg admit "$admit" '.assertions[$admit]' <<<"$out" 2>/dev/null)" "[\"$fixed\"]")"

echo "case: a plan that does not select admit_test is absent, and the proof's job is skipped"
dir="$work/absent-leg"
python3 "$work/fixture.py" answer "$dir" '{"daemon-go": {"legs": [1]}}' \
  "$(jq -nc --arg plan "$plan_test" '{"daemon-go/legs.1": [$plan]}')"
plan_of "$dir" admit-fixed-trace
check "absent" "$(is "$state" absent)"
check "  exits 0, so the producer's plan step passes" "$(is "$status" 0)"
check "  writes absent for the job's if:" "$(contains "$plan_output" '^state=absent$')"
check "  names the target" "$(contains "$reasons" "^not selected for the fixed-trace proof: $admit\$")"
evaluate "$dir" admit-fixed-trace
check "  and an evaluation is absent, never proven" "$(is "$state/$status" absent/1)"

echo "case: a whole leg whose patterns subtract admit_test's package is absent"
dir="$work/absent-whole"
python3 "$work/fixture.py" answer "$dir" '{"daemon-go": {"legs": [1]}}' \
  '{"daemon-go/legs.1": ["whole", "//packages/daemon/...", "-//packages/daemon/internal/admit:all"]}'
plan_of "$dir" admit-fixed-trace
check "absent" "$(is "$state" absent)"
check "  names the target" "$(contains "$reasons" "^not selected for the fixed-trace proof: $admit\$")"

echo "case: control, the same whole leg without the subtraction plans the proof"
dir="$work/planned-whole"
python3 "$work/fixture.py" answer "$dir" '{"daemon-go": {"legs": [1]}}' '{"daemon-go/legs.1": ["whole", "//packages/daemon/..."]}'
plan_of "$dir" admit-fixed-trace
check "planned" "$(is "$state" planned)"

echo "case: a run that selected no daemon-go/legs unit is absent"
dir="$work/absent-unit"
python3 "$work/fixture.py" answer "$dir" '{"daemon-go": {"race": [1]}}' \
  '{"daemon-go/race.1": ["//packages/daemon/internal/intake:intake_test"]}'
plan_of "$dir" admit-fixed-trace
check "absent" "$(is "$state" absent)"
check "  names the unit" "$(contains "$reasons" '^daemon-go/legs was not selected$')"

echo "case: test.xml without the fixed-trace case (a test filter dropped it) is refused"
fixed_trace missing-case "$(jq -c --arg admit "$admit" '.results[$admit].cases = {TestAdmitsTheTopIssue: "passed"}' <<<"$admit_leg")"
evaluate "$case_dir" admit-fixed-trace
refused "^$admit: missing passing assertions of $cases_at: $fixed\$"

echo "case: the fixed-trace case skipped is refused"
fixed_trace skipped-case "$(jq -c --arg admit "$admit" --arg fixed "$fixed" '.results[$admit].cases[$fixed] = "skipped"' <<<"$admit_leg")"
evaluate "$case_dir" admit-fixed-trace
refused "^$admit: a required assertion of $cases_at was skipped or failed\$"

echo "case: the fixed-trace case failed is refused"
fixed_trace failed-case "$(jq -c --arg admit "$admit" --arg fixed "$fixed" \
  '.results[$admit].cases[$fixed] = "failed" | .results[$admit].status = "FAILED"' <<<"$admit_leg")"
evaluate "$case_dir" admit-fixed-trace
refused "^$admit: terminal summary is not PASSED\$"

echo "case: admit_test served by Bazel's persistent action cache is refused"
fixed_trace local-hit "$(jq -c --arg admit "$admit" '.results[$admit].execution = "local"' <<<"$admit_leg")"
evaluate "$case_dir" admit-fixed-trace
refused "^$admit: its result is reused-local, the evidence of another invocation"

echo "case: admit_test served by a disk or remote cache is refused"
fixed_trace remote-hit "$(jq -c --arg admit "$admit" '.results[$admit].execution = "remote"' <<<"$admit_leg")"
evaluate "$case_dir" admit-fixed-trace
refused "^$admit: its result is reused-remote, the evidence of another invocation"

echo "case: a leg artifact an earlier attempt of this run left is refused"
fixed_trace earlier-attempt "$(jq -c '.client_env.GITHUB_RUN_ATTEMPT = "1"' <<<"$admit_leg")"
evaluate "$case_dir" admit-fixed-trace
refused "^the leg's Bazel invocation ran in run $run_id attempt 1, not in this run $run_id attempt $attempt\$"

echo "case: a leg artifact of another run is refused"
fixed_trace other-run "$(jq -c '.client_env.GITHUB_RUN_ID = "4700"' <<<"$admit_leg")"
evaluate "$case_dir" admit-fixed-trace
refused "^the leg's Bazel invocation ran in run 4700 attempt $attempt, not in this run $run_id attempt $attempt\$"

echo "case: an evaluation that knows no run of its own is refused"
fixed_trace no-own-run "$admit_leg"
evaluate "$case_dir" admit-fixed-trace success '' ''
refused "^the leg's Bazel invocation ran in run $run_id attempt $attempt, not in this run unknown attempt unknown\$"

echo "case: a planned leg with no artifact is refused"
fixed_trace missing-artifact none
evaluate "$case_dir" admit-fixed-trace
refused '^planned leg 1 has no bazel-bep-daemon-go-legs-1 artifact$'

echo "case: a truncated build-event stream is refused"
fixed_trace truncated "$(jq -c '.truncated = true' <<<"$admit_leg")"
evaluate "$case_dir" admit-fixed-trace
refused 'the BEP stream has no terminal lastMessage$'

echo "case: a leg whose tests got no LEGION_TEST_PG_DSN is refused"
fixed_trace no-test-env "$(jq -c '.options = [["test_timeout", "900"]]' <<<"$admit_leg")"
evaluate "$case_dir" admit-fixed-trace
refused "^the leg's Bazel invocation gave its tests no LEGION_TEST_PG_DSN, the test Postgres\$"

echo "case: a --test_env naming the variable where the client held none is refused"
fixed_trace no-client-value "$(jq -c 'del(.client_env.LEGION_TEST_PG_DSN)' <<<"$admit_leg")"
evaluate "$case_dir" admit-fixed-trace
refused "^the leg's Bazel invocation gave its tests no LEGION_TEST_PG_DSN, the test Postgres\$"

echo "case: a producing job that did not succeed is refused"
fixed_trace producer-failed "$admit_leg"
evaluate "$case_dir" admit-fixed-trace failure
refused "^daemon-go/legs's producing job ended failure, not success\$"

# The component proof's case list, read from the evaluator it tests.
component_cases=$(python3 -c '
import json, sys
sys.path.insert(0, sys.argv[1])
import ci_unit_results
print(json.dumps({label: {case: "passed" for case in cases} for label, cases in ci_unit_results.COMPONENT_CASES.items()}))
' "$script_dir")
gcp=//packages/envoy/infra/gcp:gcp_test
provider=//packages/envoy/infra/provider:provider_test
component_leg=$(jq -nc --argjson cases "$component_cases" --arg gcp "$gcp" --arg provider "$provider" '{
  targets: [$gcp, $provider],
  results: {($gcp): {status: "PASSED", execution: "remote", cases: $cases[$gcp]},
            ($provider): {status: "PASSED", execution: "executed", cases: $cases[$provider]}},
  client_env: {}, options: [["test_timeout", "1800"]]}')
component() {
  local dir="$work/$1"
  python3 "$work/fixture.py" answer "$dir" '{"envoy-infra-build": {"envoy-infra-build": [1]}}' \
    "$(jq -nc --arg gcp "$gcp" --arg provider "$provider" '{"envoy-infra-build/envoy-infra-build.1": [$gcp, $provider]}')"
  python3 "$work/fixture.py" leg "$dir/evidence/bazel-bep-envoy-infra-build-envoy-infra-build-1" "$2"
  case_dir=$dir
}

echo "case: component-inputs with every listed case passed is proven, a reused result included"
component component-proven "$component_leg"
plan_of "$case_dir" component-inputs
check "the plan is planned" "$(is "$state" planned)"
evaluate "$case_dir" component-inputs
proven

echo "case: component-inputs run under a test-name filter is refused"
component component-filter "$(jq -c '.options += [["test_filter", "TestDispatchPodMatchesGolden"]]' <<<"$component_leg")"
evaluate "$case_dir" component-inputs
refused '^component evidence uses a test-name filter instead of the complete assertions$'

summary "ci_unit_results.py's named proofs"
