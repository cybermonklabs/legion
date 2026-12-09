#!/usr/bin/env python3
"""Evaluate selected CI work from the selector's plan and Bazel's own evidence.

No selector, pass cache or check-run API lives here. ci-unit-result exposes this
verdict through a native workflow job. For each result's meaning, see
.github/ci-notes/ci.md, "The stable proof names and what each one covers".
"""

import argparse
from collections import Counter
from dataclasses import dataclass, field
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
from bazel_patterns import Graph  # noqa: E402


GCP = "//packages/envoy/infra/gcp:gcp_test"
PROVIDER = "//packages/envoy/infra/provider:provider_test"
# These are assertion-bearing tests, not a substitute selector. Both targets must
# already be in the existing selector's plan. Exact subtests prevent a parent-only
# result from standing in for the two credential forms or the other-secret mounts.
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
        "TestConstructAcceptsUnknownAzureInputsUnderPreview",
        "TestConstructAcceptsUnknownAzureInputsUnderPreview/key",
        "TestConstructAcceptsUnknownAzureInputsUnderPreview/federation",
        "TestDispatchAzureLeavesTheOtherWorkloadsUnchanged",
        "TestDispatchAzureLeavesTheOtherWorkloadsUnchanged/key",
        "TestDispatchAzureLeavesTheOtherWorkloadsUnchanged/federation",
        "TestDispatchResolverRefusesInvalidInputs",
        "TestDispatchRefusesAnAzureMisconfigurationBeforeRegistering",
        "TestConstructRefusesAnAzureMisconfigurationBeforeRegistering",
        "TestConstructRefusesASeedInAnAzureInput",
        "TestDispatchRefusesAnNKeySeedInAPlainInput",
        "TestConstructRefusesAFractionalDispatchInteger",
        "TestDispatchClusterOnlyRefusesEveryDispatchInput",
        "TestDispatchEveryInputIsLiveOrRefusedUnderClusterOnly",
        "TestDispatchWithNatsAudienceRefusesAnExistingClusterByWhatItStillNeeds",
        "TestSeedMountPermissions",
        "TestSeedMountPermissions/unrelated/gcp:Dispatch's_other_secrets,_seeded",
        "TestSeedMountPermissions/unrelated/gcp:Dispatch's_other_secrets,_token",
        "TestProductionRender",
        "TestProductionRenderSeesAOneInputChange",
        "TestProductionRenderHarnessMatchesPulumitest",
    ),
    PROVIDER: (
        "TestConstructRefusesAFractionInEveryIntegerInput",
        "TestSchemaServesTheDispatchComponentWithItsSecrets",
    ),
}

_COMPONENT_SUBCASES = {
    "TestConstructTakesAnswererInputsFromAnotherResource": ("azure chat", "chat endpoint"),
    "TestDispatchResolverRefusesInvalidInputs": (
        "an Azure endpoint without its quota", "a zero Azure quota", "a negative Azure quota",
        "an Azure deployment without the endpoint", "an Azure quota without the endpoint",
        "an Azure key without the endpoint", "an Azure tenant without either endpoint",
        "an Azure client without either endpoint", "an Azure audience without either endpoint",
        "both Azure credential forms", "an Azure endpoint without a credential",
        "an Azure tenant without its client", "an Azure client without its tenant",
        "an Azure audience with the key form", "an empty Azure audience",
    ),
    "TestConstructRefusesASeedInAnAzureInput": (
        "a seed inside the Azure endpoint", "a seed as the Azure deployment",
        "a seed inside the Azure key secret id", "a seed as the Azure tenant", "a seed as the Azure client",
    ),
    "TestDispatchRefusesAnNKeySeedInAPlainInput": ("a seed in the Azure federation audience",),
    "TestDispatchClusterOnlyRefusesEveryDispatchInput": (
        "azureEmbedEndpoint", "azureEmbedDeployment", "azureEmbedTokensPerMinute", "azureEmbedKeySecret",
        "azureTenantId", "azureClientId", "azureFederationAudience",
    ),
    "TestDispatchWithNatsAudienceRefusesAnExistingClusterByWhatItStillNeeds": (
        "the Secret Manager add-on off and the keyless Azure sign-in",
        "the Secret Manager add-on off and azureEmbedKeySecret",
        "the Secret Manager add-on off, azureEmbedKeySecret and chatTokenSecret",
    ),
    "TestConstructRefusesAFractionalDispatchInteger": (
        "azureEmbedTokensPerMinute 2.5 must be a whole number",
        "azureEmbedTokensPerMinute -0.5 must be a whole number",
        "azureEmbedTokensPerMinute 1e+19 is outside the 64-bit integer range",
        "azureEmbedTokensPerMinute +Inf is outside the 64-bit integer range",
        "azureEmbedTokensPerMinute must be a whole number within the 64-bit integer range (not echoed, as it is secret)",
    ),
}
COMPONENT_CASES[GCP] += tuple(
    f"{test}/{case.replace(' ', '_')}"
    for test, cases in _COMPONENT_SUBCASES.items() for case in cases
)
COMPONENT_CASES[PROVIDER] += (
    "TestConstructRefusesAFractionInEveryIntegerInput/envoy-infra:gcp:Dispatch/azureEmbedTokensPerMinute",
    "TestConstructRefusesAFractionInEveryIntegerInput/envoy-infra:gcp:Dispatch/azureEmbedTokensPerMinute/a_seed_as_the_name",
)


class Refused(Exception):
    """Evidence is missing, unsuccessful or inconsistent."""


@dataclass(frozen=True)
class Proof:
    caller: str
    subject: str
    unit: str = ""
    cases: dict = field(default_factory=dict)

    @property
    def native(self):
        return not self.unit

    @property
    def artifact_prefix(self):
        return "bazel-bep-" + self.unit.replace("/", "-") if self.unit else ""

    @property
    def name(self):
        return f"{self.caller} / unit {self.subject}"


PROOFS = {
    "openapi": Proof("envoy-go-build", "envoy-go-build/openapi"),
    "component-inputs": Proof(
        "envoy-infra-build", "envoy-infra-build/component-inputs",
        "envoy-infra-build/envoy-infra-build", COMPONENT_CASES,
    ),
}
EXIT = {"proven": 0, "refused": 1, "absent": 3, "planned": 0}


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


def selected_plan(proof, changes, reached):
    """Read the planned legs, never derive them from completed artifacts."""
    if proof.native:
        return {}, "planned", []
    if changes.get("result") != "success":
        raise Refused("changes did not succeed, so its selected-leg plan is unavailable")
    outputs = changes.get("outputs", {})
    if outputs.get("selector_failed") == "true":
        raise Refused("the selector reported selector_failed=true")
    units = json.loads(outputs["bazel_units"])
    job, unit = proof.unit.split("/", 1)
    legs = units.get(job, {}).get(unit)
    if legs is None:
        return {}, "absent", [f"{proof.unit} was not selected"]
    if not isinstance(legs, list) or not legs or any(type(n) is not int or n < 1 for n in legs):
        raise Refused(f"{proof.unit}: the planned leg list must be nonempty positive integers")
    if len(set(legs)) != len(legs):
        raise Refused(f"{proof.unit}: the plan repeats a leg")
    plan = {}
    required = set(proof.cases)
    covered = set()
    for leg in sorted(legs):
        path = Path(reached) / job / f"{unit}.{leg}.txt"
        body = lines(path)
        if not body:
            raise Refused(f"{path}: the planned selected leg has an empty target list")
        whole = body[0] == "whole"
        if whole:
            if len(body) == 1:
                raise Refused(f"{path}: whole has no target patterns")
            if required:
                # Reuse the existing pattern reader. This checks coverage only. It
                # neither chooses targets nor creates another split of the unit.
                membership = Graph(required).evaluate(body[1:])
                if membership is None:
                    raise Refused(f"{path}: required-target membership is not readable")
                covered.update(membership)
        else:
            covered.update(labels(body, path) & required)
        plan[leg] = {"whole": whole, "targets": None if whole else body}
    missing = required - covered
    if missing:
        return plan, "absent", ["not selected for complete component coverage: " + ", ".join(sorted(missing))]
    return plan, "planned", []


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
    # Same provenance fields and values as bazel-test's test-results.jsonl.
    if result.get("cachedLocally") is True:
        return "reused-local"
    if result.get("executionInfo", {}).get("cachedRemotely") is True:
        return "reused-remote"
    return "executed"


def reject_component_filter(events):
    canonical = [e["structuredCommandLine"] for e in events
                 if e.get("structuredCommandLine", {}).get("commandLineLabel") == "canonical"]
    if len(canonical) != 1:
        raise Refused("component evidence has no unique canonical Bazel command line")
    options = [option for section in canonical[0].get("sections", [])
               for option in section.get("optionList", {}).get("option", [])]
    for option in options:
        name, value = option.get("optionName"), option.get("optionValue", "")
        if (name == "test_filter" and value) or (name == "test_arg" and value.startswith(("-test.run", "-test.skip"))):
            raise Refused("component evidence uses a test-name filter instead of the complete assertions")
        if name == "test_env" and (value == "PRODUCTION_RENDER_OUT" or
                                   (value.startswith("PRODUCTION_RENDER_OUT=") and value != "PRODUCTION_RENDER_OUT=")):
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


def evaluate_leg(folder, planned, proof):
    targets = labels(lines(Path(folder) / "targets.txt"), f"{folder}/targets.txt")
    if not planned["whole"] and targets != set(planned["targets"]):
        raise Refused(f"{folder}: targets.txt differs from the selector's planned targets")
    bep = Path(folder) / "bep.json"
    if not targets and (not planned["whole"] or bep.exists()):
        raise Refused(f"{folder}: a selected leg has no targets")
    events = read_bep(bep) if targets else []
    if proof.cases and targets:
        reject_component_filter(events)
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
    rows, assertions = [], {}
    for label in sorted(targets):
        summary = summaries[label]
        observations = results[label]
        if summary.get("overallStatus") != "PASSED":
            raise Refused(f"{label}: terminal summary is not PASSED")
        if summary.get("totalRunCount", 0) != len(observations):
            raise Refused(f"{label}: missing shard, run or attempt results")
        passing = set()
        required = set(proof.cases.get(label, ()))
        for identity, result in observations:
            if result.get("status") != "PASSED":
                raise Refused(f"{label}: a test result is not PASSED")
            source = execution(result)
            rows.append({"id": identity, "status": result["status"], "execution": source})
            if label in proof.cases:
                cases = xml_cases(folder, result)
                passing.update(name for name, passed in cases.items() if passed)
                if any(not passed and name in required for name, passed in cases.items()):
                    raise Refused(f"{label}: a required assertion was skipped or failed")
        if label in proof.cases:
            missing = required - passing
            if missing:
                raise Refused(f"{label}: missing passing assertions: " + ", ".join(sorted(missing)))
            assertions[label] = sorted(required)
    # The provenance index is derived from BEP. If present it must agree,
    # including result ids and reused/executed provenance. It is not a pass cache.
    index = Path(folder) / "test-results.jsonl"
    try:
        indexed = [json.loads(line) for line in lines(index)]
    except FileNotFoundError:
        pass
    else:
        if Counter(map(json_key, indexed)) != Counter(map(json_key, rows)):
            raise Refused(f"{index}: provenance index differs from raw BEP")
    return {"state": "proven", "targets": sorted(targets), "results": rows, "assertions": assertions}


def openapi_versions(argv):
    if len(argv) < 3 or Path(argv[0]).name != "dispatch" or argv[1] != "openapi":
        raise Refused("native receipt did not execute the dispatch binary's openapi command")
    args = argv[2:]
    if args == ["--check"]:
        return {1, 2}
    if len(args) == 3 and args[0:2] == ["--check", "--version"] and args[2] in ("1", "2"):
        return {int(args[2])}
    raise Refused("native receipt is not openapi --check over committed entries")


def evaluate_native(receipts, run_id, run_attempt):
    files = sorted(Path(receipts).glob("*.json"))
    if not files:
        raise Refused("the native OpenAPI command has no receipt")
    covered, commands = set(), []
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
        commands.append(row)
    if covered != {1, 2}:
        raise Refused("the native OpenAPI command did not check both API versions")
    return commands


def verdict(proof, changes, reached, evidence, receipts, run_id, run_attempt, plan_only=False, outcomes=None):
    result = {"schema": 1, "name": proof.name, "unit": proof.unit or None,
              "state": "refused", "planned_legs": [], "legs": {}, "native": [], "reasons": []}
    outcomes = outcomes or {}
    try:
        plan, state, reasons = selected_plan(proof, changes, reached)
        result.update(planned_legs=list(plan), state=state, reasons=reasons)
        if state == "absent" or plan_only:
            return result
        seen = set()
        for leg, planned in plan.items():
            if outcomes.get(str(leg)) != "success":
                raise Refused(f"planned leg {leg} ended {outcomes.get(str(leg), 'missing')}, not success")
            folder = Path(evidence) / f"{proof.artifact_prefix}-{leg}"
            if not folder.is_dir():
                # Two or more planned legs and one uploaded artifact: it lands in evidence itself.
                raise Refused(f"planned leg {leg} has no {folder.name} artifact")
            row = evaluate_leg(folder, planned, proof)
            if seen & set(row["targets"]):
                raise Refused("selected target membership overlaps between legs")
            seen.update(row["targets"])
            result["legs"][str(leg)] = row
        if set(proof.cases) - seen:
            raise Refused("a required component target was planned but omitted from execution")
        if not proof.native and not seen:
            raise Refused("empty selected work cannot produce a successful proof")
        if proof.native:
            result["native"] = evaluate_native(receipts, run_id, run_attempt)
        result["state"] = "proven"
    except (Refused, OSError, ValueError, KeyError, TypeError, AttributeError, ET.ParseError) as error:
        result["state"] = "refused"
        result["reasons"].append(str(error) if isinstance(error, Refused) else f"{type(error).__name__}: {error}")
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
                                help="execute the native command and record its real exit status")
    record.add_argument("--receipt", required=True)
    record.add_argument("command", nargs=argparse.REMAINDER)
    for mode in ("plan", "evaluate"):
        sub = commands.add_parser(mode, parents=[run])
        identity = sub.add_mutually_exclusive_group(required=True)
        identity.add_argument("--proof", choices=PROOFS)
        identity.add_argument("--unit", help="an existing selector unit, caller/unit without [legs]")
        sub.add_argument("--changes", type=Path)
        sub.add_argument("--reached", type=Path, default=Path("bazel-reached"))
        sub.add_argument("--evidence", type=Path, default=Path("evidence"))
        sub.add_argument("--receipts", type=Path, default=Path("receipts"))
        sub.add_argument("--outcomes", type=Path, help="JSON object: planned leg number to workflow job result")
        sub.add_argument("--github-output", type=Path)
    args = parser.parse_args()
    if args.mode == "record-openapi":
        try:
            return record_openapi(args)
        except (Refused, OSError) as error:
            parser.error(str(error))
    if args.unit:
        if args.unit.count("/") != 1 or "[" in args.unit or any(not p for p in args.unit.split("/")):
            parser.error("--unit must be caller/unit without [legs]")
        proof = Proof(args.unit.split("/", 1)[0], args.unit, args.unit)
    else:
        proof = PROOFS[args.proof]
    try:
        changes = read_json(args.changes) if args.changes else {}
        result = verdict(proof, changes, args.reached, args.evidence, args.receipts,
                         args.run_id, args.run_attempt, args.mode == "plan",
                         read_json(args.outcomes) if args.outcomes else {})
    except (OSError, ValueError) as error:
        result = {"schema": 1, "name": proof.name, "state": "refused", "reasons": [str(error)]}
    print(json.dumps(result, sort_keys=True))
    if args.github_output:
        # actions/download-artifact extracts a lone match into its path itself, so the action
        # downloads one planned leg by name into a folder of that name, and more by pattern.
        legs, prefix = result.get("planned_legs", []), proof.artifact_prefix
        name = f"{prefix}-{legs[0]}" if prefix and len(legs) == 1 else ""
        pattern = f"{prefix}-*" if prefix and len(legs) > 1 else ""
        with args.github_output.open("a") as output:
            output.write(f"state={result['state']}\n")
            output.write(f"artifact-name={name}\n")
            output.write(f"artifact-pattern={pattern}\n")
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a") as output:
            output.write(f"### {proof.name}: {result['state']}\n\n")
            for reason in result["reasons"]:
                output.write(f"- {reason}\n")
            output.write("\n```json\n" + json.dumps(result, indent=2, sort_keys=True) + "\n```\n")
    return EXIT[result["state"]]


if __name__ == "__main__":
    sys.exit(main())
