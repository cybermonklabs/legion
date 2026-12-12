#!/usr/bin/env python3
"""Evaluate selected CI work from the immutable configured plan and Bazel's own evidence.

No selector, pass cache or check-run API lives here. plan and evaluate judge one configured unit's
requested legs, and a proof declared in .github/ci/stable-proofs.json judges its required cases
after that unit's evaluation; .github/actions/ci-unit-result runs both as steps of a workflow job.
Each leg's invocation.json names the run, plan and attempt that produced it, so a leg that passed in
an earlier attempt of the plan's run still counts after a rerun of the failed jobs. plan exits
non-zero only for a refused plan, and evaluate exits 0 only for proven. For each result's meaning,
see .github/ci-notes/ci.md, "The stable proof names and what each one covers".
"""

import argparse
import json
import os
from pathlib import Path, PurePosixPath
import sys
from typing import NamedTuple
from urllib.parse import unquote, urlparse
import xml.etree.ElementTree as ET

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "bazel"))
from bazel_patterns import ConfigurationsFailed, parse_attempt, read_configured_plan  # noqa: E402


PROOFS_FILE = Path(__file__).resolve().parents[2] / ".github" / "ci" / "stable-proofs.json"


class Proof(NamedTuple):
    source: str
    name: str
    unit: str
    targets: dict[str, list[str]]
    refuse_name_filters: bool
    refuse_test_env: list[str]


class Refused(Exception):
    """Evidence is missing, unsuccessful or inconsistent."""


# Every fault a judgement turns into a refusal, naming the fault, rather than a traceback.
FAULTS = (Refused, ConfigurationsFailed, OSError, ValueError, KeyError, TypeError, AttributeError, ET.ParseError)


def artifact_prefix(unit):
    return "bazel-bep-" + unit.replace("/", "-")


def new_result(name, unit=None):
    """The one result envelope every judgement prints, refused until the judgement completes."""
    return {"schema": 1, "name": name, "unit": unit, "state": "refused", "planned_legs": [],
            "legs": {}, "assertions": {}, "reasons": []}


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


def valid_unit(unit):
    return (isinstance(unit, str) and unit.count("/") == 1 and "[" not in unit
            and all(unit.split("/")))


def load_proofs(path):
    """Read the declarations file, validate it and return its proofs.

    Each Go case is spelt as rules_go's test.xml spells it, where a subtest name's spaces
    become underscores."""
    def unique_object(pairs):
        value = {}
        for key, item in pairs:
            if key in value:
                raise Refused(f"repeated key {key!r}")
            value[key] = item
        return value

    try:
        document = json.loads(Path(path).read_text(), object_pairs_hook=unique_object)
    except (Refused, OSError, ValueError) as error:
        raise Refused(f"{path}: cannot read declarations: {error}") from error
    if not isinstance(document, dict):
        raise Refused(f"{path}: declarations must be an object")
    if type(document.get("schema")) is not int or document["schema"] != 1:
        raise Refused(f"{path}: declarations schema must be 1")
    unknown = set(document) - {"schema", "proofs"}
    if unknown:
        raise Refused(f"{path}: unknown top-level keys: " + ", ".join(sorted(unknown)))
    proofs = document.get("proofs")
    if not isinstance(proofs, dict) or not proofs:
        raise Refused(f"{path}: proofs must be a nonempty object")
    for proof_id, proof in proofs.items():
        source = f"{path}: proof {proof_id!r}"
        if not isinstance(proof, dict):
            raise Refused(f"{source}: declaration must be an object")
        unknown = set(proof) - {"name", "unit", "targets", "refuse_name_filters", "refuse_test_env"}
        if unknown:
            raise Refused(f"{source}: unknown keys: " + ", ".join(sorted(unknown)))
        missing = {"name", "unit", "targets"} - set(proof)
        if missing:
            raise Refused(f"{source}: missing required keys: " + ", ".join(sorted(missing)))
        if not isinstance(proof["name"], str) or not proof["name"]:
            raise Refused(f"{source}: name must be a nonempty string")
        unit = proof["unit"]
        if not valid_unit(unit):
            raise Refused(f"{source}: unit must be caller/unit without [legs]")
        targets = proof["targets"]
        if not isinstance(targets, dict) or not targets:
            raise Refused(f"{source}: targets must be a nonempty object")
        labels(targets, f"{source}: targets")
        for label, cases in targets.items():
            if (not isinstance(cases, list) or not cases
                    or any(not isinstance(case, str) or not case for case in cases)):
                raise Refused(f"{source}: {label}: cases must be a nonempty list of nonempty strings")
            if len(cases) != len(set(cases)):
                raise Refused(f"{source}: {label}: cases must not repeat")
        name_filters = proof.get("refuse_name_filters", False)
        if not isinstance(name_filters, bool):
            raise Refused(f"{source}: refuse_name_filters must be a boolean")
        variables = proof.get("refuse_test_env", [])
        if (not isinstance(variables, list)
                or any(not isinstance(variable, str) or not variable for variable in variables)):
            raise Refused(f"{source}: refuse_test_env must be a list of nonempty strings")
        proofs[proof_id] = Proof(f"{path} proof {proof_id!r}", proof["name"], unit,
                                 targets, name_filters, variables)
    return proofs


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


def reject_proof_filter(events, proof):
    if not proof.refuse_name_filters and not proof.refuse_test_env:
        return
    canonical = [e["structuredCommandLine"] for e in events
                 if e.get("structuredCommandLine", {}).get("commandLineLabel") == "canonical"]
    if len(canonical) != 1:
        raise Refused("proof evidence has no unique canonical Bazel command line")
    options = [option for section in canonical[0].get("sections", [])
               for option in section.get("optionList", {}).get("option", [])]
    for option in options:
        name, value = option.get("optionName"), option.get("optionValue", "")
        # Go's flag package reads a flag after one dash or two. rules_go's wrapper turns
        # TESTBRIDGE_TEST_ONLY into -test.run, which is how --test_filter reaches the test.
        if proof.refuse_name_filters and (
                (name == "test_filter" and value)
                or (name == "test_arg" and value.lstrip("-").startswith(("test.run", "test.skip")))
                or (name == "test_env" and sets_env(value, "TESTBRIDGE_TEST_ONLY"))):
            raise Refused("proof evidence uses a test-name filter instead of the complete assertions")
        for variable in proof.refuse_test_env:
            if name == "test_env" and sets_env(value, variable):
                raise Refused(f"proof evidence sets refused --test_env {variable}")


def report_path(folder, result, name, kind, report):
    outputs = [o for o in result.get("testActionOutput", []) if o.get("name") == name]
    if len(outputs) != 1:
        raise Refused(f"{kind} result has no unique {name} output")
    uri = urlparse(outputs[0]["uri"])
    if uri.scheme != "file" or "/testlogs/" not in uri.path:
        raise Refused(f"{kind} {report} has no local testlogs path")
    relative = PurePosixPath(unquote(uri.path.split("/testlogs/", 1)[1]))
    if relative.is_absolute() or ".." in relative.parts:
        raise Refused(f"{kind} {report} escapes its artifact")
    return Path(folder) / "testlogs" / relative


def xml_cases(folder, result):
    root = ET.parse(report_path(folder, result, "test.xml", "rules_go", "test.xml")).getroot()
    if root.tag != "testsuites":
        raise Refused("rules_go test.xml is not rules_go's testsuites report")
    cases = {}
    for case in root.iter("testcase"):
        name = case.get("name")
        if not name or name in cases:
            raise Refused("rules_go test.xml has an unnamed or repeated testcase")
        cases[name] = not any(case.find(tag) is not None for tag in ("failure", "error", "skipped"))
    if not cases:
        raise Refused("rules_go test.xml contains no assertions")
    return cases


def playwright_cases(folder, result):
    # The file's name and place are playwrightReport in tools/bazelci/cmd/bazel-cache/playwright.go,
    # which reads the same native report for the Bazel cache.
    report = read_json(report_path(folder, result, "test.outputs/playwright-report.json",
                                  "Playwright", "report"))
    if not isinstance(report, dict) or not isinstance(report.get("suites"), list):
        raise Refused("Playwright report holds no suites")
    cases = {}

    def walk(path, suite):
        path = path + [suite["title"]]
        for spec in suite.get("specs", []):
            name = " > ".join(path + [spec["title"]])
            if name in cases:
                raise Refused(f"Playwright report repeats case {name!r}")
            tests = spec.get("tests", [])
            passed = bool(tests)
            for test in tests:
                status = test.get("status")
                if status not in ("expected", "flaky", "skipped", "unexpected"):
                    raise Refused(f"Playwright report case {name!r} has unknown status {status!r}")
                attempts = test.get("results")
                passed = (passed and status in ("expected", "flaky")
                          and test.get("expectedStatus") == "passed"
                          and isinstance(attempts, list) and bool(attempts)
                          and attempts[-1].get("status") == "passed")
            cases[name] = passed
        for child in suite.get("suites", []):
            walk(path, child)

    for suite in report["suites"]:
        walk([], suite)
    if not cases:
        raise Refused("Playwright report holds no case")
    return cases


# Prefer Playwright's own report to the test.xml stub Bazel writes for every result.
REPORT_READERS = {
    "test.outputs/playwright-report.json": playwright_cases,
    "test.xml": xml_cases,
}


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


def required_missing(plan, required):
    """The required targets that no requested configured group of the plan selects."""
    covered = set().union(*(planned["labels"] for planned in plan.values()))
    return set(required) - covered


def proof_assertions(legs, proof):
    """Judge each target's declared cases from its own native report, after each leg's
    command-line policy. Return each target's required cases only when all passed."""
    required = proof.targets
    source = proof.source
    assertions = {}
    for folder, events, results in legs:
        if events:
            reject_proof_filter(events, proof)
        for label in sorted(set(required) & set(results)):
            cases, passing = set(required[label]), set()
            for _, payload in results[label]:
                outputs = {output.get("name") for output in payload.get("testActionOutput", [])}
                reader = next((reader for name, reader in REPORT_READERS.items() if name in outputs), None)
                if reader is None:
                    raise Refused(f"{label}: it wrote no native report the proof can read")
                reported = reader(folder, payload)
                failed = sorted(name for name, passed in reported.items() if not passed and name in cases)
                if failed:
                    raise Refused(f"{label}: required assertions of {source} were skipped or failed: " + ", ".join(failed))
                passing.update(name for name, passed in reported.items() if passed)
            if cases - passing:
                raise Refused(f"{label}: missing passing assertions of {source}: " + ", ".join(sorted(cases - passing)))
            assertions[label] = sorted(cases)
    if set(required) - set(assertions):
        raise Refused(f"required targets of {source} were planned but omitted from execution: "
                      + ", ".join(sorted(set(required) - set(assertions))))
    return assertions


def verdict(name, unit, plan_path, proof, evidence, producer, head, run_id, attempt):
    """Judge one configured unit's requested groups. A declared proof needs every required target in
    those groups: on a pull-request plan it is absent without them, and a full plan without them is
    refused. Given evidence, judge every planned leg's artifact and invocation identity, after its
    producing job's result, and then the proof's required cases. With no evidence this is plan
    mode: the plan alone is read."""
    result = new_result(name, unit)
    try:
        plan, state, reasons, profile, plan_attempt, plan_sha256 = selected_plan(unit, plan_path, head, run_id, attempt)
        if proof is not None and state == "planned":
            missing = required_missing(plan, proof.targets)
            if missing:
                if profile != "pull-request":
                    raise Refused(f"full required population omits required targets of {proof.source}: "
                                  + ", ".join(sorted(missing)))
                state, reasons = "absent", ["not selected for complete required-target coverage: " + ", ".join(sorted(missing))]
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
        if proof is not None:
            result["assertions"] = proof_assertions(legs, proof)
        result["state"] = "proven"
    except FAULTS as error:
        refuse(result, error)
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="mode", required=True)
    plan = commands.add_parser("plan", help="read the unit's plan: planned, absent or refused")
    evaluate = commands.add_parser("evaluate", help="judge every planned leg's artifact: proven, absent or refused")
    for sub in (plan, evaluate):
        identity = sub.add_mutually_exclusive_group(required=True)
        identity.add_argument("--proof", help="a proof id from the declarations file")
        identity.add_argument("--unit", help="a source caller/unit, without [legs]")
        sub.add_argument("--proofs", type=Path, default=PROOFS_FILE)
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
    result = None
    if args.proof is None:
        unit, proof = args.unit, None
        if not valid_unit(unit):
            parser.error("--unit must be caller/unit without [legs]")
        name = f"{unit.split('/', 1)[0]} / unit {unit}"
    else:
        try:
            # Only a named proof reads the declarations: a generic unit aggregate judges the
            # configured plan alone, so no fault of that file decides it.
            proofs = load_proofs(args.proofs)
            if args.proof not in proofs:
                raise Refused(f"{args.proofs}: unknown proof id {args.proof!r}")
            proof = proofs[args.proof]
        except FAULTS as error:
            result = new_result(args.proof)
            refuse(result, error)
        else:
            name, unit = proof.name, proof.unit
    if result is None:
        result = verdict(name, unit, args.plan, proof, args.evidence, args.result,
                         args.head, args.run_id, args.run_attempt)
    outputs = [f"state={result['state']}"]
    if args.mode == "plan":
        # The download steps of .github/actions/ci-unit-result/action.yml read these.
        legs = result["planned_legs"]
        outputs += [f"artifact-name={artifact_prefix(unit)}-{legs[0]}" if len(legs) == 1 else "artifact-name=",
                    f"artifact-pattern={artifact_prefix(unit)}-*" if len(legs) > 1 else "artifact-pattern="]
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
