#!/usr/bin/env python3
"""Evaluate selected CI work from the selector's plan and Bazel's own evidence.

No selector, pass cache or check-run API lives here. plan and evaluate judge one selector unit's
planned legs, and the component-inputs proof judges its required cases after that unit's
evaluation; .github/actions/ci-unit-result runs both as steps of a workflow job. record-openapi
runs the OpenAPI command and writes its receipt, and openapi judges the receipts. plan exits
non-zero only for a refused plan, and evaluate and openapi exit 0 only for proven. For each
result's meaning, see .github/ci-notes/ci.md, "The stable proof names and what each one covers".
"""

import argparse
import json
import os
from pathlib import Path, PurePosixPath
import subprocess
import sys
import time
from urllib.parse import unquote, urlparse
import xml.etree.ElementTree as ET

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "bazel"))
from bazel_patterns import ConfigurationsFailed, parse_attempt, read_configured_plan  # noqa: E402


GCP = "//packages/envoy/infra/gcp:gcp_test"
PROVIDER = "//packages/envoy/infra/provider:provider_test"
# These are assertion-bearing tests, not a substitute selector. Both targets must
# already be in the existing selector's plan. Exact subtests prevent a parent-only
# result from standing in for the two credential forms or the other-secret mounts.
# Each name is spelt as rules_go's test.xml spells it, where Go writes a subtest
# name's spaces as underscores.
COMPONENT_CASES = {
    GCP: (
        "TestConstructTakesAzureInputsFromAnotherResource",
        "TestConstructTakesAzureInputsFromAnotherResource/key",
        "TestConstructTakesAzureInputsFromAnotherResource/federation",
        "TestDispatchPodWithAzureKeyMatchesGolden",
        "TestDispatchGrantsTheAzureKeyAccessorOnlyWithTheKeyForm",
        "TestDispatchRegistersTheAzureKeySecretProviderClassOnlyWithTheKeyForm",
        "TestDispatchPodWithAzureFederationMatchesGolden",
        "TestDispatchProjectsTheTokenForTheGivenAudience",
        "TestDispatchPodMatchesGolden",
        "TestDispatchRegistersNoAzureResourceUnset",
        "TestDispatchPodWithAzureAnswererMatchesGolden",
        "TestConstructTakesAnswererInputsFromAnotherResource",
        "TestConstructTakesAnswererInputsFromAnotherResource/azure_chat",
        "TestConstructTakesAnswererInputsFromAnotherResource/chat_endpoint",
        "TestConstructAcceptsUnknownAzureInputsUnderPreview",
        "TestConstructAcceptsUnknownAzureInputsUnderPreview/key",
        "TestConstructAcceptsUnknownAzureInputsUnderPreview/federation",
        "TestDispatchAzureLeavesTheOtherWorkloadsUnchanged",
        "TestDispatchAzureLeavesTheOtherWorkloadsUnchanged/key",
        "TestDispatchAzureLeavesTheOtherWorkloadsUnchanged/federation",
        "TestDispatchResolverRefusesInvalidInputs",
        "TestDispatchResolverRefusesInvalidInputs/an_Azure_endpoint_without_its_quota",
        "TestDispatchResolverRefusesInvalidInputs/a_zero_Azure_quota",
        "TestDispatchResolverRefusesInvalidInputs/a_negative_Azure_quota",
        "TestDispatchResolverRefusesInvalidInputs/an_Azure_deployment_without_the_endpoint",
        "TestDispatchResolverRefusesInvalidInputs/an_Azure_quota_without_the_endpoint",
        "TestDispatchResolverRefusesInvalidInputs/an_Azure_key_without_the_endpoint",
        "TestDispatchResolverRefusesInvalidInputs/an_Azure_tenant_without_either_endpoint",
        "TestDispatchResolverRefusesInvalidInputs/an_Azure_client_without_either_endpoint",
        "TestDispatchResolverRefusesInvalidInputs/an_Azure_audience_without_either_endpoint",
        "TestDispatchResolverRefusesInvalidInputs/both_Azure_credential_forms",
        "TestDispatchResolverRefusesInvalidInputs/an_Azure_endpoint_without_a_credential",
        "TestDispatchResolverRefusesInvalidInputs/an_Azure_tenant_without_its_client",
        "TestDispatchResolverRefusesInvalidInputs/an_Azure_client_without_its_tenant",
        "TestDispatchResolverRefusesInvalidInputs/an_Azure_audience_with_the_key_form",
        "TestDispatchResolverRefusesInvalidInputs/an_empty_Azure_audience",
        "TestDispatchRefusesAnAzureMisconfigurationBeforeRegistering",
        "TestConstructRefusesAnAzureMisconfigurationBeforeRegistering",
        "TestConstructRefusesASeedInAnAzureInput",
        "TestConstructRefusesASeedInAnAzureInput/a_seed_inside_the_Azure_endpoint",
        "TestConstructRefusesASeedInAnAzureInput/a_seed_as_the_Azure_deployment",
        "TestConstructRefusesASeedInAnAzureInput/a_seed_inside_the_Azure_key_secret_id",
        "TestConstructRefusesASeedInAnAzureInput/a_seed_as_the_Azure_tenant",
        "TestConstructRefusesASeedInAnAzureInput/a_seed_as_the_Azure_client",
        "TestDispatchRefusesAnNKeySeedInAPlainInput",
        "TestDispatchRefusesAnNKeySeedInAPlainInput/a_seed_in_the_Azure_federation_audience",
        "TestConstructRefusesAFractionalDispatchInteger",
        "TestConstructRefusesAFractionalDispatchInteger/azureEmbedTokensPerMinute_2.5_must_be_a_whole_number",
        "TestConstructRefusesAFractionalDispatchInteger/azureEmbedTokensPerMinute_-0.5_must_be_a_whole_number",
        "TestConstructRefusesAFractionalDispatchInteger/azureEmbedTokensPerMinute_1e+19_is_outside_the_64-bit_integer_range",
        "TestConstructRefusesAFractionalDispatchInteger/azureEmbedTokensPerMinute_+Inf_is_outside_the_64-bit_integer_range",
        "TestConstructRefusesAFractionalDispatchInteger/azureEmbedTokensPerMinute_must_be_a_whole_number_within_the_64-bit_integer_range_(not_echoed,_as_it_is_secret)",
        "TestDispatchClusterOnlyRefusesEveryDispatchInput",
        "TestDispatchClusterOnlyRefusesEveryDispatchInput/azureEmbedEndpoint",
        "TestDispatchClusterOnlyRefusesEveryDispatchInput/azureEmbedDeployment",
        "TestDispatchClusterOnlyRefusesEveryDispatchInput/azureEmbedTokensPerMinute",
        "TestDispatchClusterOnlyRefusesEveryDispatchInput/azureEmbedKeySecret",
        "TestDispatchClusterOnlyRefusesEveryDispatchInput/azureTenantId",
        "TestDispatchClusterOnlyRefusesEveryDispatchInput/azureClientId",
        "TestDispatchClusterOnlyRefusesEveryDispatchInput/azureFederationAudience",
        "TestDispatchEveryInputIsLiveOrRefusedUnderClusterOnly",
        "TestDispatchWithNatsAudienceRefusesAnExistingClusterByWhatItStillNeeds",
        "TestDispatchWithNatsAudienceRefusesAnExistingClusterByWhatItStillNeeds/the_Secret_Manager_add-on_off_and_the_keyless_Azure_sign-in",
        "TestDispatchWithNatsAudienceRefusesAnExistingClusterByWhatItStillNeeds/the_Secret_Manager_add-on_off_and_azureEmbedKeySecret",
        "TestDispatchWithNatsAudienceRefusesAnExistingClusterByWhatItStillNeeds/the_Secret_Manager_add-on_off,_azureEmbedKeySecret_and_chatTokenSecret",
        "TestSeedMountPermissions",
        "TestSeedMountPermissions/unrelated/gcp:Dispatch's_other_secrets,_seeded",
        "TestSeedMountPermissions/unrelated/gcp:Dispatch's_other_secrets,_token",
        "TestProductionRender",
        "TestProductionRenderSeesAOneInputChange",
        "TestProductionRenderHarnessMatchesPulumitest",
    ),
    PROVIDER: (
        "TestConstructRefusesAFractionInEveryIntegerInput",
        "TestConstructRefusesAFractionInEveryIntegerInput/envoy-infra:gcp:Dispatch/azureEmbedTokensPerMinute",
        "TestConstructRefusesAFractionInEveryIntegerInput/envoy-infra:gcp:Dispatch/azureEmbedTokensPerMinute/a_seed_as_the_name",
        "TestSchemaServesTheDispatchComponentWithItsSecrets",
    ),
}
# Where a refusal of a listed case says the list lives, so that a renamed test finds its entry.
CASE_LIST = "COMPONENT_CASES in .github/scripts/ci_unit_results.py"
# The named component proof's check name and the declared unit whose legs it judges. A generic
# --unit caller/unit is named `<caller> / unit <caller>/<unit>`, and the OpenAPI proof has no unit.
COMPONENT = "component-inputs"
COMPONENT_NAME = "envoy-infra-build / unit envoy-infra-build/component-inputs"
COMPONENT_UNIT = "envoy-infra-build/envoy-infra-build"
OPENAPI_NAME = "envoy-go-build / unit envoy-go-build/openapi"


class Refused(Exception):
    """Evidence is missing, unsuccessful or inconsistent."""


# Every fault a judgement turns into a refusal, naming the fault, rather than a traceback.
FAULTS = (Refused, ConfigurationsFailed, OSError, ValueError, KeyError, TypeError, AttributeError, ET.ParseError)


def artifact_prefix(unit):
    return "bazel-bep-" + unit.replace("/", "-")


def new_result(name, unit=None):
    """The one result envelope every judgement prints, refused until the judgement completes."""
    return {"schema": 1, "name": name, "unit": unit, "state": "refused", "planned_legs": [],
            "legs": {}, "assertions": {}, "receipts": [], "reasons": []}


def refuse(result, error):
    result["state"] = "refused"
    result["reasons"].append(str(error) if isinstance(error, Refused) else f"{type(error).__name__}: {error}")


def read_json(path):
    return json.loads(Path(path).read_text())


def json_key(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"))


def lines(path):
    return [line.strip() for line in Path(path).read_text().splitlines() if line.strip()]


def labels(values, source):
    if len(values) != len(set(values)) or any(not v.startswith("//") or ":" not in v for v in values):
        raise Refused(f"{source}: expected unique, explicit main-repository target labels")
    return set(values)


def selected_plan(unit, path, head, run_id, attempt):
    """Read the immutable requested groups, never infer selection from completed artifacts."""
    document = read_configured_plan(path, head, run_id, attempt)
    if document["outputs"]["planner_failed"] != "false":
        raise Refused("configured planning failed (planner_failed is not false), so no unit can be proven")
    job, name = unit.split("/", 1)
    entries = [entry for entry in document["entries"]
               if (entry["caller"], entry["unit"]) == (job, name)]
    if not entries:
        raise Refused(f"{unit}: configured group is missing from the successful plan")
    plan = {}
    for entry in entries:
        if not entry["selected"]:
            continue
        if entry["leg"] in plan:
            raise Refused(f"{unit}: configured plan repeats a requested leg")
        if len(entry["groups"]) != 1:
            raise Refused(f"{unit}: dedicated unit proof requires one configured invocation per leg")
        requested = set()
        for group in entry["groups"]:
            if group["execution"] != "bazel" or group["command"] != "test":
                raise Refused(f"{unit}: unit proof requires native Bazel test evidence")
            requested.update(labels(group["labels"], group["labels_file"]))
        if not requested:
            raise Refused(f"{unit}: selected group has no requested targets")
        plan[entry["leg"]] = {"labels": requested, "entry": entry["entry"],
                              "workflow": entry["workflow"],
                              "configuration": entry["groups"][0]["configuration"]}
    meta = (document["profile"], document["run_attempt"], document["plan_sha256"])
    return ((plan, "planned", [], *meta) if plan
            else ({}, "absent", [f"{unit} was not selected"], *meta))


def read_bep(path):
    events = [json.loads(line) for line in Path(path).read_text().splitlines() if line.strip()]
    if not events or events[-1].get("lastMessage") is not True:
        raise Refused(f"{path}: the BEP stream has no terminal lastMessage")
    posted, announced = set(), set()
    for event in events:
        key = json_key(event["id"])
        if key in posted:
            raise Refused(f"{path}: the BEP repeats an event id")
        posted.add(key)
        announced.update(json_key(child) for child in event.get("children", []))
        if "aborted" in event:
            raise Refused(f"{path}: an event was aborted")
    if announced - posted:
        raise Refused(f"{path}: the BEP omits announced terminal evidence")
    started = [e["started"] for e in events if "started" in e]
    finished = [e["finished"] for e in events if "buildFinished" in e["id"] and "finished" in e]
    if len(started) != 1 or started[0].get("command") != "test":
        raise Refused(f"{path}: expected one Bazel test invocation")
    if len(finished) != 1 or "exitCode" not in finished[0] or finished[0]["exitCode"].get("code", 0) != 0:
        raise Refused(f"{path}: the Bazel invocation did not finish successfully")
    return events


def execution(result):
    if result.get("cachedLocally") is True:
        return "reused-local"
    if result.get("executionInfo", {}).get("cachedRemotely") is True:
        return "reused-remote"
    return "executed"


def sets_env(value, variable):
    """Whether a --test_env value sets variable for the test: by its name alone, which passes the
    client's own value, or with a nonempty value."""
    return value == variable or (value.startswith(variable + "=") and value != variable + "=")


def reject_component_filter(events):
    canonical = [e["structuredCommandLine"] for e in events
                 if e.get("structuredCommandLine", {}).get("commandLineLabel") == "canonical"]
    if len(canonical) != 1:
        raise Refused("component evidence has no unique canonical Bazel command line")
    options = [option for section in canonical[0].get("sections", [])
               for option in section.get("optionList", {}).get("option", [])]
    for option in options:
        name, value = option.get("optionName"), option.get("optionValue", "")
        # Go's flag package reads a flag after one dash or two. rules_go's wrapper turns
        # TESTBRIDGE_TEST_ONLY into -test.run, which is how --test_filter reaches the test.
        if ((name == "test_filter" and value)
                or (name == "test_arg" and value.lstrip("-").startswith(("test.run", "test.skip")))
                or (name == "test_env" and sets_env(value, "TESTBRIDGE_TEST_ONLY"))):
            raise Refused("component evidence uses a test-name filter instead of the complete assertions")
        if name == "test_env" and sets_env(value, "PRODUCTION_RENDER_OUT"):
            raise Refused("PRODUCTION_RENDER_OUT disables golden comparison")


def xml_cases(folder, result):
    outputs = [o for o in result.get("testActionOutput", []) if o.get("name") == "test.xml"]
    if len(outputs) != 1:
        raise Refused("component result has no unique test.xml output")
    uri = urlparse(outputs[0]["uri"])
    if uri.scheme != "file" or "/testlogs/" not in uri.path:
        raise Refused("component test.xml has no local testlogs path")
    relative = PurePosixPath(unquote(uri.path.split("/testlogs/", 1)[1]))
    if relative.is_absolute() or ".." in relative.parts:
        raise Refused("component test.xml escapes its artifact")
    root = ET.parse(Path(folder) / "testlogs" / relative).getroot()
    if root.tag != "testsuites":
        raise Refused("component test.xml is not rules_go's testsuites report")
    cases = {}
    for case in root.iter("testcase"):
        name = case.get("name")
        if not name or name in cases:
            raise Refused("component test.xml has an unnamed or repeated testcase")
        cases[name] = not any(case.find(tag) is not None for tag in ("failure", "error", "skipped"))
    if not cases:
        raise Refused("component test.xml contains no assertions")
    return cases


def evaluate_leg(folder, planned, head, run_id, plan_attempt, current_attempt, plan_sha256):
    """Require the requested labels and separate plan-producer vs invocation-execution provenance."""
    invocation = read_json(Path(folder) / "invocation.json")
    expected_keys = {"head", "run_id", "plan_run_attempt", "run_attempt",
                     "plan_sha256", "workflow", "entry", "configuration"}
    if not isinstance(invocation, dict) or set(invocation) != expected_keys:
        raise Refused(f"{folder}: native evidence invocation identity does not match provenance contract")
    if (invocation["head"] != head
            or invocation["run_id"] != run_id
            or invocation["plan_run_attempt"] != plan_attempt
            or invocation["plan_sha256"] != plan_sha256
            or invocation["workflow"] != planned["workflow"]
            or invocation["entry"] != planned["entry"]
            or invocation["configuration"] != planned["configuration"]):
        raise Refused(f"{folder}: native evidence belongs to another run, head, plan, workflow or configuration")
    inv_attempt = parse_attempt(invocation["run_attempt"])
    if inv_attempt < parse_attempt(plan_attempt) or inv_attempt > parse_attempt(current_attempt):
        raise Refused(f"{folder}: invocation run_attempt {invocation['run_attempt']} is outside plan attempt {plan_attempt}..{current_attempt}")
    targets = labels(lines(Path(folder) / "targets.txt"), f"{folder}/targets.txt")
    if targets != planned["labels"]:
        raise Refused(f"{folder}: targets.txt differs from the configured requested targets")
    if not targets:
        raise Refused(f"{folder}: a selected leg has no targets")
    events = read_bep(Path(folder) / "bep.json")
    summaries, results = {}, {}
    for event in events:
        identity = event["id"]
        if "testSummary" in identity:
            label = identity["testSummary"]["label"]
            if label in summaries:
                raise Refused(f"{folder}: multiple summaries for {label}")
            summaries[label] = event.get("testSummary", {})
        if "testResult" in identity:
            label = identity["testResult"]["label"]
            results.setdefault(label, []).append((identity["testResult"], event.get("testResult", {})))
    if set(summaries) != targets or set(results) != targets:
        raise Refused(f"{folder}: selected targets and terminal test evidence differ")
    rows = []
    for label in sorted(targets):
        summary = summaries[label]
        observations = results[label]
        if summary.get("overallStatus") != "PASSED":
            raise Refused(f"{label}: terminal summary is not PASSED")
        if summary.get("totalRunCount", 0) != len(observations):
            raise Refused(f"{label}: missing shard, run or attempt results")
        for identity, result in observations:
            if result.get("status") != "PASSED":
                raise Refused(f"{label}: a test result is not PASSED")
            rows.append({"id": identity, "status": result["status"], "execution": execution(result)})
    return rows, events, results, invocation


def component_missing(plan):
    """The required assertion-bearing targets missing from requested configured groups."""
    covered = set().union(*(entry["labels"] for entry in plan.values())) if plan else set()
    return set(COMPONENT_CASES) - covered


def component_assertions(legs):
    """Judge the listed cases of the judged legs, each its folder, BEP events and test results:
    every leg ran with no test-name filter, and both targets reported every listed case as passed.
    Return each target's listed cases."""
    assertions = {}
    for folder, events, results in legs:
        if events:
            reject_component_filter(events)
        for label in sorted(set(COMPONENT_CASES) & set(results)):
            cases, passing = set(COMPONENT_CASES[label]), set()
            for _, payload in results[label]:
                reported = xml_cases(folder, payload)
                if any(not passed and name in cases for name, passed in reported.items()):
                    raise Refused(f"{label}: a required assertion of {CASE_LIST} was skipped or failed")
                passing.update(name for name, passed in reported.items() if passed)
            if cases - passing:
                raise Refused(f"{label}: missing passing assertions of {CASE_LIST}: " + ", ".join(sorted(cases - passing)))
            assertions[label] = sorted(cases)
    if set(COMPONENT_CASES) - set(assertions):
        raise Refused("a required component target was planned but omitted from execution")
    return assertions


def verdict(name, unit, plan_path, component, evidence, producer, head, run_id, attempt):
    """Judge requested configured groups, their native evidence and required assertions."""
    result = new_result(name, unit)
    try:
        plan, state, reasons, profile, plan_attempt, plan_sha256 = selected_plan(unit, plan_path, head, run_id, attempt)
        if component and state == "planned":
            missing = component_missing(plan)
            if missing:
                if profile != "pull-request":
                    raise Refused("full required population omits component assertion targets: " + ", ".join(sorted(missing)))
                state, reasons = "absent", ["not selected for complete component coverage: " + ", ".join(sorted(missing))]
        result.update(planned_legs=list(plan), plan_run_attempt=plan_attempt, state=state, reasons=reasons)
        if state == "absent" or evidence is None:
            return result
        if producer != "success":
            raise Refused(f"{unit}'s producing job ended {producer or 'missing'}, not success")
        legs, seen = [], set()
        for leg, planned in plan.items():
            folder = Path(evidence) / f"{artifact_prefix(unit)}-{leg}"
            if not folder.is_dir():
                raise Refused(f"planned leg {leg} has no {folder.name} artifact")
            rows, events, results, identity = evaluate_leg(
                folder, planned, head, run_id, plan_attempt, attempt, plan_sha256)
            if seen & set(results):
                raise Refused("selected target membership overlaps between legs")
            seen.update(results)
            result["legs"][str(leg)] = {
                "run_attempt": identity["run_attempt"],
                "plan_run_attempt": identity["plan_run_attempt"],
                "workflow": identity["workflow"],
                "targets": sorted(results),
                "results": rows,
            }
            legs.append((folder, events, results))
        if not seen:
            raise Refused("empty selected work cannot produce a successful proof")
        if component:
            result["assertions"] = component_assertions(legs)
        result["state"] = "proven"
    except FAULTS as error:
        refuse(result, error)
    return result


def openapi_versions(argv):
    if len(argv) < 3 or Path(argv[0]).name != "dispatch" or argv[1] != "openapi":
        raise Refused("native receipt did not execute the dispatch binary's openapi command")
    args = argv[2:]
    if args == ["--check"]:
        return {1, 2}
    if len(args) == 3 and args[0:2] == ["--check", "--version"] and args[2] in ("1", "2"):
        return {int(args[2])}
    raise Refused("native receipt is not openapi --check over committed entries")


def openapi_verdict(receipts, run_id, run_attempt):
    """Judge the OpenAPI command's receipts: completed, exit 0, of this run and attempt, and over
    both API versions together. No Bazel result and no producer job result counts."""
    result = new_result(OPENAPI_NAME)
    try:
        files = sorted(Path(receipts).glob("*.json"))
        if not files:
            raise Refused("the native OpenAPI command has no receipt")
        covered, rows = set(), []
        for path in files:
            row = read_json(path)
            if row.get("schema") != 1 or row.get("kind") != "openapi":
                raise Refused(f"{path}: unexpected native receipt schema")
            if (row.get("run_id"), row.get("run_attempt")) != (run_id, run_attempt):
                raise Refused(f"{path}: the receipt belongs to another run or attempt")
            if row.get("state") != "completed" or type(row.get("exit_code")) is not int or row["exit_code"] != 0:
                raise Refused(f"{path}: the native command did not complete successfully")
            versions = openapi_versions(row["argv"])
            if row.get("versions") != sorted(versions):
                raise Refused(f"{path}: version coverage differs from the recorded command")
            covered.update(versions)
            rows.append(row)
        if covered != {1, 2}:
            raise Refused("the native OpenAPI command did not check both API versions")
        result.update(state="proven", receipts=rows)
    except FAULTS as error:
        refuse(result, error)
    return result


def record_openapi(args):
    argv = args.command
    if argv[:1] == ["--"]:
        argv = argv[1:]
    versions = openapi_versions(argv)
    path = Path(args.receipt)
    path.parent.mkdir(parents=True, exist_ok=True)
    # Invalidate an old receipt before invocation. Cancellation cannot leave a pass.
    row = {"schema": 1, "kind": "openapi", "run_id": args.run_id,
           "run_attempt": args.run_attempt, "state": "started", "argv": argv,
           "versions": sorted(versions), "exit_code": None, "started_ns": time.time_ns()}
    path.write_text(json.dumps(row) + "\n")
    try:
        code = subprocess.run(argv, check=False).returncode
    except OSError as error:
        row["error"] = str(error)
        code = 127
    row.update(state="completed", exit_code=code, finished_ns=time.time_ns())
    path.write_text(json.dumps(row) + "\n")
    return code if code >= 0 else 1


def main():
    run = argparse.ArgumentParser(add_help=False)
    run.add_argument("--run-id", default=os.environ.get("GITHUB_RUN_ID", ""))
    run.add_argument("--run-attempt", default=os.environ.get("GITHUB_RUN_ATTEMPT", ""))
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="mode", required=True)
    record = commands.add_parser("record-openapi", parents=[run],
                                 help="execute the OpenAPI command and record its real exit status")
    record.add_argument("--receipt", required=True)
    record.add_argument("command", nargs=argparse.REMAINDER)
    openapi = commands.add_parser("openapi", parents=[run],
                                  help="judge the OpenAPI command's receipts of this run and attempt")
    openapi.add_argument("--receipts", type=Path, required=True)
    openapi.set_defaults(github_output=None)
    plan = commands.add_parser("plan", help="read the unit's plan: planned, absent or refused")
    evaluate = commands.add_parser("evaluate", help="judge every planned leg's artifact: proven, absent or refused")
    for sub in (plan, evaluate):
        identity = sub.add_mutually_exclusive_group(required=True)
        identity.add_argument("--proof", choices=[COMPONENT])
        identity.add_argument("--unit", help="a source caller/unit")
        sub.add_argument("--plan", type=Path, required=True)
        sub.add_argument("--head", default=os.environ.get("GITHUB_SHA", ""))
        sub.add_argument("--run-id", default=os.environ.get("GITHUB_RUN_ID", ""))
        sub.add_argument("--run-attempt", default=os.environ.get("GITHUB_RUN_ATTEMPT", ""))
        sub.add_argument("--github-output", type=Path)
    plan.set_defaults(evidence=None, result="")
    evaluate.add_argument("--evidence", type=Path, default=Path("evidence"))
    evaluate.add_argument("--result", default="",
                          help="the result of the unit's producing job, needs.<job>.result: success whenever a leg is planned")
    args = parser.parse_args()
    if args.mode == "record-openapi":
        try:
            return record_openapi(args)
        except (Refused, OSError) as error:
            parser.error(str(error))
    if args.mode == "openapi":
        result = openapi_verdict(args.receipts, args.run_id, args.run_attempt)
        outputs, passed = [], result["state"] == "proven"
    else:
        if args.proof:
            name, unit = COMPONENT_NAME, COMPONENT_UNIT
        else:
            unit = args.unit
            if unit.count("/") != 1 or "[" in unit or any(not p for p in unit.split("/")):
                parser.error("--unit must be caller/unit without [legs]")
            name = f"{unit.split('/', 1)[0]} / unit {unit}"
        result = verdict(name, unit, args.plan, bool(args.proof), args.evidence, args.result,
                         args.head, args.run_id, args.run_attempt)
        outputs = [f"state={result['state']}"]
        if args.mode == "plan":
            # The download steps of .github/actions/ci-unit-result/action.yml read these.
            legs, prefix = result["planned_legs"], artifact_prefix(unit)
            outputs += [f"artifact-name={prefix}-{legs[0]}" if len(legs) == 1 else "artifact-name=",
                        f"artifact-pattern={prefix}-*" if len(legs) > 1 else "artifact-pattern="]
            passed = result["state"] != "refused"
        else:
            passed = result["state"] == "proven"
    print(json.dumps(result, sort_keys=True))
    if args.github_output:
        with args.github_output.open("a") as output:
            output.writelines(line + "\n" for line in outputs)
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a") as output:
            output.write(f"### {result['name']}: {result['state']}\n\n")
            for reason in result["reasons"]:
                output.write(f"- {reason}\n")
            output.write("\n```json\n" + json.dumps(result, indent=2, sort_keys=True) + "\n```\n")
    return 0 if passed else 1


if __name__ == "__main__":
    sys.exit(main())
