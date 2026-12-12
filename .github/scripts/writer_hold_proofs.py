#!/usr/bin/env python3
"""Read writer-hold CI evidence for one pull-request head, online or offline.

The reader uses ci.yaml's selected-leg plan, Bazel provenance, terminal BEP
results, test.xml reports and test.log files. It binds forced-order Go event
files to the producing job's steps by their event times, not their filenames.

writer-hold requires four executed Bazel targets, five error-path tests in both
the native and 2.15.3 wrapper reports, and five forced-order rows on each server.
runtime-exclusion requires the runtime parent and 26 version/case rows exactly
once, with no unknown runtime rows, plus the five native error-path tests.
streams-operator-made requires the writer-hold unit's executed race results and
the linked server's census-barrier row. Both forced-order checks require all three
steps to succeed and reject any top-level test failure or skip in their files.
Required Bazel targets must contain no testcase failure, error or skip, and no
Go SKIP log line.
Every planned Bazel result must be executed, not cached, with race=true and no
test-name filter. The native writer and wrapper each require shards 1 through 4
in one run and attempt. Exit 0 is the only pass.
"""

import argparse
from collections import Counter, defaultdict
from datetime import datetime
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from urllib.parse import urlparse
import xml.etree.ElementTree as ET

sys.dont_write_bytecode = True
import ci_unit_results as ci  # noqa: E402


REPOSITORY = "cybermonklabs/legion"
WORKFLOW = ".github/workflows/ci.yaml"
JOB = "envoy-infra-build / envoy-infra-build-share"
BAZEL_JOB = "envoy-infra-build"
RUNTIME_UNIT = "runtime-exclusion"
WRITER = "//packages/envoy/infra/writerhold:writerhold_test"
WRAPPER = "//packages/envoy/infra/writerhold:writerhold_buckets_2153_race_test"
REQUIRED_SHARDS = {WRITER: 4, WRAPPER: 4}
PROOF_POLICY = ci.Proof("writer hold reader", "writer hold checks", "", {}, True, [])
DRIVER = "//packages/envoy/infra/writerhold/holdnative/holddriver:holddriver_test"
WRITER_PACKAGE = "github.com/sjawhar/envoy/infra/writerhold"
STREAMS_PACKAGE = "github.com/sjawhar/envoy/infra/streams"
ERROR_PATH_TESTS = (
    "TestHoldStopsWhenAnOrdinaryClientIsAdmittedDuringTheHold",
    "TestHoldStopsWhenAServerRestartIsSkipped",
    "TestHoldStopsWhenAStreamBarrierIsSkipped",
    "TestHoldRunsNoCallbackAfterAFailedProof",
    "TestHoldStopsOnAnAllowedServerOriginatedWrite",
)
RUNTIME_VERSIONS = ("2.15.1", "2.15.3")
RUNTIME_CASES = (
    "existing-client", "new-client", "reconnect", "new-ordinary-credential",
    "operator-auth-only", "queued-work", "server-originated-write", "unknown-row",
    "unenforcing-replica", "incomplete-restart", "unsupported-topology", "release", "abort",
)
FORCED_WRITER_TESTS = (
    "TestForcedOrderHoldACreateAcrossTheRestart",
    "TestForcedOrderHoldAKVWriteAcrossTheRestart",
    "TestForcedOrderHoldBucketBarrierAcrossTheRestart",
    "TestForcedOrderHoldBucketBarrierWithinOneTerm",
    "TestForcedOrderHoldBucketBarrierLeaderChange",
)
FORCED_STEPS = {
    "linked": "Forced-order tests of the writer hold on the hooked nats-server the module links",
    "2.15.3": "Forced-order tests of the writer hold on the hooked nats-server v2.15.3",
    "2.10.29": "Forced-order tests of the writer hold on the hooked nats-server v2.10.29",
}
CHECKS = {
    "writer-hold": {
        "proof": "c-writer-hold-ci",
        "units": {"writer-hold": (
            WRITER, WRAPPER, "//packages/envoy/infra/buckets:buckets_test",
            "//packages/envoy/infra/writerhold/holdnative:holdnative_test",
        )},
        "xml": {WRITER: ERROR_PATH_TESTS},
        "logs": {WRAPPER: ERROR_PATH_TESTS},
        "exact_xml": {},
        "forced": {version: {WRITER_PACKAGE: FORCED_WRITER_TESTS} for version in FORCED_STEPS},
    },
    "runtime-exclusion": {
        "proof": "c-runtime-exclusion",
        "units": {RUNTIME_UNIT: (DRIVER,), "writer-hold": (WRITER,)},
        "xml": {
            DRIVER: ("TestRuntimeExclusion",) + tuple(
                f"TestRuntimeExclusion/{version}/{case}"
                for version in RUNTIME_VERSIONS for case in RUNTIME_CASES
            ),
            WRITER: ERROR_PATH_TESTS,
        },
        "logs": {},
        "exact_xml": {DRIVER: "TestRuntimeExclusion/"},
        "forced": {},
    },
    "streams-operator-made": {
        "proof": "c-streams-operator-made-ci",
        "units": {"writer-hold": ()}, "xml": {}, "logs": {}, "exact_xml": {},
        "forced": {"linked": {STREAMS_PACKAGE: ("TestForcedOrderCensusBarrier",)}},
    },
}
FAULTS = ci.FAULTS + (IndexError, OverflowError)


def reason(report, message):
    message = str(message)
    if message not in report["reasons"]:
        report["reasons"].append(message)


def guarded(report, source, function, *args):
    try:
        return function(*args)
    except FAULTS as error:
        reason(report, f"{source}: {error}")
        return None


def positive_id(value):
    if not re.fullmatch(r"[1-9][0-9]*", str(value)):
        raise ValueError(f"expected a positive decimal id, got {value!r}")
    return str(value)


def check_run_id(job):
    return positive_id(urlparse(job["check_run_url"]).path.rstrip("/").split("/")[-1])


def selected_plan(evidence, unit, report):
    directory = evidence / "bazel-reached" / BAZEL_JOB
    paths = sorted(directory.glob(f"{unit}.*.txt"))
    if not paths:
        reason(report, f"{unit} was not planned at this head: a head without its results has no pass")
    plan = {}
    for path in paths:
        def read_leg():
            match = re.fullmatch(re.escape(unit) + r"\.([1-9][0-9]*)\.txt", path.name)
            if match is None:
                raise ci.Refused("planned leg filename must contain a positive integer")
            leg = int(match[1])
            body = ci.lines(path)
            if not body or body == ["whole"]:
                raise ci.Refused("planned leg has no labels or whole-unit patterns")
            whole = body[0] == "whole"
            planned = body[1:] if whole else ci.labels(body, path)
            return leg, whole, planned
        parsed = guarded(report, str(path), read_leg)
        if parsed is not None:
            leg, whole, planned = parsed
            plan[leg] = (whole, planned)
    return plan


def result_source(label, identity):
    return (f"{label} shard {identity.get('shard', 'missing')} run {identity.get('run', 'missing')} "
            f"attempt {identity.get('attempt', 'missing')}")


def read_reports(folder, label, identity, payload, specification, observed, report):
    source = result_source(label, identity)
    xml_path = guarded(report, source, ci.report_path, folder, payload, "test.xml", "Bazel", "test.xml")
    if xml_path is not None:
        root = guarded(report, f"{source} {xml_path}", ET.parse, xml_path)
        if root is not None:
            for case in root.iter("testcase"):
                for tag in ("skipped", "failure", "error"):
                    if case.find(tag) is not None:
                        reason(report, f"{source}: {tag} testcase {case.get('name')!r} in {xml_path}")
    if label in specification["xml"]:
        cases = guarded(report, f"{source} test.xml", ci.xml_cases, folder, payload)
        if cases is not None:
            prefix = specification["exact_xml"].get(label)
            for name, passed in cases.items():
                observed["xml"][label][name]["passed" if passed else "failed"] += 1
                if prefix and name.startswith(prefix) and name not in specification["xml"][label]:
                    reason(report, f"{source}: unexpected runtime testcase {name!r} in {xml_path}")
    log_path = guarded(report, source, ci.report_path, folder, payload, "test.log", "Bazel", "test.log")
    if log_path is not None:
        log_lines = guarded(report, f"{source} {log_path}", ci.lines, log_path)
        if log_lines is not None:
            for line in log_lines:
                if "--- SKIP:" in line:
                    reason(report, f"{source}: {log_path}: {line!r}")
                if label in specification["logs"]:
                    match = re.match(r"^--- PASS: (\S+) \(", line)
                    if match:
                        observed["logs"][label][match[1]]["passed"] += 1


def judge_leg_policy(events, results, required, report):
    guarded(report, "Bazel test-name policy", ci.reject_proof_filter, events, PROOF_POLICY)
    canonical = [event["structuredCommandLine"] for event in events
                 if event.get("structuredCommandLine", {}).get("commandLineLabel") == "canonical"]
    options = [option for command in canonical for section in command.get("sections", [])
               for option in section.get("optionList", {}).get("option", [])]
    race = [option for option in options
            if re.fullmatch(r"@@?rules_go(?:\+[^/]*)?//go/config:race", option.get("optionName", ""))]
    if len(race) != 1 or race[0].get("optionValue") != "true":
        reason(report, f"canonical Bazel command does not establish rules_go race=true: {race}")
    coverage = {}
    for label in set(required) & set(results) & set(REQUIRED_SHARDS):
        groups = defaultdict(list)
        for identity, _ in results[label]:
            group = (identity.get("configuration", {}).get("id"), identity.get("run"), identity.get("attempt"))
            groups[group].append(identity.get("shard"))
        coverage[label] = []
        expected = list(range(1, REQUIRED_SHARDS[label] + 1))
        if len(groups) != 1:
            reason(report, f"{label}: expected one configuration/run/attempt, found {len(groups)}")
        for (configuration, run, attempt), shards in groups.items():
            coverage[label].append({"configuration": configuration, "run": run, "attempt": attempt, "shards": shards})
            if type(run) is not int or run != 1 or type(attempt) is not int or attempt != 1:
                reason(report, f"{label}: expected run 1 attempt 1, found run {run} attempt {attempt}")
            if any(type(shard) is not int for shard in shards) or Counter(shards) != Counter(expected):
                reason(report, f"{label} run {run} attempt {attempt}: expected shards {expected}, found {shards}")
        for event in events:
            if event.get("id", {}).get("testSummary", {}).get("label") == label:
                count = event.get("testSummary", {}).get("shardCount")
                if count is not None and count != REQUIRED_SHARDS[label]:
                    reason(report, f"{label}: summary shardCount is {count}, expected {REQUIRED_SHARDS[label]}")
    return {"race_options": race, "required_shards": coverage}


def judge_units(evidence, specification, expected, report):
    observed = {kind: defaultdict(lambda: defaultdict(Counter)) for kind in ("xml", "logs")}
    for unit, required in specification["units"].items():
        plan = selected_plan(evidence, unit, report)
        unit_report = {"planned_legs": sorted(plan), "legs": {}, "required_targets": list(required)}
        report["units"][unit] = unit_report
        seen = set()
        for leg, (whole, planned) in sorted(plan.items()):
            folder = evidence / (ci.artifact_prefix(f"{BAZEL_JOB}/{unit}") + f"-{leg}")
            leg_report = {"whole": whole, "planned": sorted(planned), "targets": [], "results": []}
            unit_report["legs"][str(leg)] = leg_report
            if not folder.is_dir():
                reason(report, f"{unit} planned leg {leg}: missing artifact folder {folder}")
                continue
            evaluated = guarded(report, f"{unit} leg {leg}", ci.evaluate_leg,
                                folder, whole, planned, f"{BAZEL_JOB}/{unit}", leg, expected)
            if evaluated is None:
                continue
            rows, events, results, provenance = evaluated
            leg_report.update(targets=sorted(results), results=rows, provenance=provenance)
            leg_report["policy"] = guarded(report, f"{unit} leg {leg} policy",
                                           judge_leg_policy, events, results, required, report)
            overlap = seen & set(results)
            if overlap:
                reason(report, f"{unit}: targets occur in more than one planned leg: {', '.join(sorted(overlap))}")
            seen.update(results)
            for label, entries in results.items():
                for identity, payload in entries:
                    state = ci.execution(payload)
                    if state != "executed":
                        reason(report, f"{result_source(label, identity)}: {state}, not executed")
                    if label in required:
                        read_reports(folder, label, identity, payload, specification, observed, report)
        unit_report["found_targets"] = sorted(seen)
        for label in required:
            if label not in seen:
                reason(report, f"{unit}: required target missing from evaluated targets: {label}")
    for kind in ("xml", "logs"):
        for label, names in specification[kind].items():
            population = {"kind": kind, "target": label, "required": list(names), "found": {}}
            report["populations"].append(population)
            for name in names:
                counts = observed[kind][label][name]
                passed, failed = counts["passed"], counts["failed"]
                population["found"][name] = {"passed": passed, "failed": failed}
                if not passed or failed:
                    reason(report, f"{label}: required {kind} row {name}: {passed} passed, {failed} failed or skipped")
                if label in specification["exact_xml"] and kind == "xml" and passed + failed > 1:
                    reason(report, f"{label}: duplicate required testcase {name}: {passed + failed} occurrences")


def timestamp_ns(value):
    # Keep all nine fractional digits. Rounding can change a step-window boundary.
    match = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)", value)
    if match is None:
        raise ValueError(f"invalid event or step time {value!r}")
    base = datetime.fromisoformat(match[1] + match[3].replace("Z", "+00:00"))
    return int(base.timestamp()) * 1_000_000_000 + int((match[2] or "0").ljust(9, "0"))


def judge_forced(evidence, job, specification, report):
    steps, bindings = {}, {version: [] for version in FORCED_STEPS}
    for version, name in FORCED_STEPS.items():
        matches = [step for step in job["steps"] if step.get("name") == name]
        step_report = {"step": name, "version": version, "files": [], "conclusion": None}
        report["forced_order"]["steps"].append(step_report)
        if len(matches) != 1:
            reason(report, f"forced-order step {name!r}: expected one step, found {len(matches)} (missing or repeated)")
            continue
        step = matches[0]
        step_report["conclusion"] = step.get("conclusion")
        if step.get("conclusion") != "success":
            reason(report, f"forced-order step {name!r}: conclusion {step.get('conclusion')!r}, not success")
        def window():
            start, end = timestamp_ns(step["started_at"]), timestamp_ns(step["completed_at"])
            if start > end:
                raise ci.Refused("step ends before it starts")
            return start - 1_000_000_000, end + 1_000_000_000
        bounds = guarded(report, name, window)
        if bounds is not None:
            steps[version] = bounds
    directory = evidence / f"go-test-events-{check_run_id(job)}"
    if not directory.is_dir():
        reason(report, f"missing forced-order artifact folder {directory}")
    for path in sorted(directory.glob("forced-order-*.jsonl")):
        events, times = [], []
        body = guarded(report, str(path), ci.lines, path)
        for number, line in enumerate(body or [], 1):
            def read_event():
                event = json.loads(line)
                if not isinstance(event.get("Action"), str) or not event.get("Package"):
                    raise ci.Refused("Go event has no Action or Package")
                return event, timestamp_ns(event["Time"])
            parsed = guarded(report, f"{path}:{number}", read_event)
            if parsed is not None:
                event, time = parsed
                events.append(event)
                times.append(time)
        file_report = {"file": str(path), "step": None, "version": None,
                       "event_count": len(events), "rows": []}
        report["forced_order"]["bindings"].append(file_report)
        if not times:
            reason(report, f"{path}: forced-order file has no timed events")
            continue
        first, last = min(times), max(times)
        file_report.update(first_event_ns=first, last_event_ns=last)
        fits = [version for version, (start, end) in steps.items() if start <= first and last <= end]
        if len(fits) != 1:
            reason(report, f"{path}: fits {len(fits)} forced-order step windows, expected exactly one: {fits}")
        else:
            version = fits[0]
            file_report.update(step=FORCED_STEPS[version], version=version)
            bindings[version].append(file_report)
        counts = defaultdict(Counter)
        for event in events:
            test, action = event.get("Test"), event["Action"]
            if test and "/" not in test:
                counts[(event["Package"], test)][action] += 1
                if action in ("fail", "skip"):
                    reason(report, f"{path}: top-level test {event['Package']}/{test} has a {action} event")
        file_report["rows"] = [
            {"package": package, "test": test, **{action: row[action] for action in ("run", "pass", "fail", "skip")}}
            for (package, test), row in sorted(counts.items())
        ]
    for step_report in report["forced_order"]["steps"]:
        version = step_report["version"]
        files = bindings[version]
        step_report["files"] = [item["file"] for item in files]
        if len(files) != 1:
            reason(report, f"forced-order step {step_report['step']!r}: expected exactly one file, found {len(files)}")
        for package, names in specification["forced"].get(version, {}).items():
            population = {"kind": "go-events", "version": version, "package": package,
                          "required": list(names), "found": {}}
            report["populations"].append(population)
            for name in names:
                rows = [row for file in files for row in file["rows"]
                        if row["package"] == package and row["test"] == name]
                counts = {action: sum(row[action] for row in rows) for action in ("pass", "fail", "skip")}
                population["found"][name] = counts
                if counts != {"pass": 1, "fail": 0, "skip": 0}:
                    reason(report, f"forced-order {version} {package}/{name}: expected one pass and no fail/skip, found {counts}")


def judge(evidence, specification, report):
    run = guarded(report, "run.json", ci.read_json, evidence / "run.json")
    job = guarded(report, "job.json", ci.read_json, evidence / "job.json")
    for filename, document in (("run.json", run), ("job.json", job)):
        if not isinstance(document, dict):
            reason(report, f"{filename}: expected a JSON object")
    if not isinstance(run, dict) or not isinstance(job, dict):
        return
    report.update(head=run.get("head_sha"), run_id=run.get("id"),
                  run_attempt=job.get("run_attempt"), job_id=job.get("id"))
    if not isinstance(report["head"], str) or not re.fullmatch(r"[0-9a-f]{40}", report["head"]):
        reason(report, "run.json: head_sha must contain 40 lowercase hexadecimal digits")
    if run.get("path") != WORKFLOW or run.get("event") != "pull_request":
        reason(report, "run.json: expected a ci.yaml pull_request run")
    if job.get("name") != JOB:
        reason(report, f"job.json: expected job {JOB!r}, found {job.get('name')!r}")
    if job.get("head_sha") != report["head"] or job.get("run_id") != report["run_id"]:
        reason(report, "job.json: job head or run id differs from run.json")
    if job.get("conclusion") != "success":
        reason(report, f"job {JOB!r}: conclusion {job.get('conclusion')!r}, not success")
    run_id = guarded(report, "run.json id", positive_id, report["run_id"])
    attempt = guarded(report, "job.json run_attempt", positive_id, report["run_attempt"])
    guarded(report, "job.json id", positive_id, report["job_id"])
    if run_id is not None and attempt is not None:
        expected = ci.ExpectedProvenance(report["head"], run_id, attempt)
        judge_units(evidence, specification, expected, report)
    if specification["forced"]:
        guarded(report, "forced-order evidence", judge_forced, evidence, job, specification, report)


def gh(*arguments):
    command = ["gh", *arguments]
    completed = subprocess.run(command, capture_output=True, text=True, check=False)
    if completed.returncode:
        raise ci.Refused(f"{' '.join(command)} exited {completed.returncode}: "
                         + (completed.stderr.strip() or completed.stdout.strip()))
    return completed.stdout


def api_list(endpoint, key):
    pages = json.loads(gh("api", "--paginate", "--slurp", f"repos/{REPOSITORY}/{endpoint}"))
    return [item for page in pages for item in page[key]]


def online(args, evidence, specification, report):
    runs = api_list(f"actions/workflows/ci.yaml/runs?head_sha={args.head}&event=pull_request&per_page=100", "workflow_runs")
    runs = [run for run in runs if run.get("head_sha") == args.head
            and run.get("path") == WORKFLOW and run.get("event") == "pull_request"]
    if args.run:
        runs = [run for run in runs if str(run["id"]) == args.run]
    if not runs:
        raise ci.Refused(f"no ci.yaml pull_request run for head {args.head}"
                         + (f" matching --run {args.run}" if args.run else ""))
    run = max(runs, key=lambda item: int(item["id"]))
    report["run_id"] = run["id"]
    (evidence / "run.json").write_text(json.dumps(run) + "\n")
    jobs = api_list(f"actions/runs/{run['id']}/jobs?filter=latest&per_page=100", "jobs")
    producer = None
    for name in ("changes", JOB):
        matches = [job for job in jobs if job.get("name") == name]
        if len(matches) != 1:
            reason(report, f"expected one job {name!r}, found {len(matches)}")
            continue
        job = matches[0]
        if job.get("conclusion") != "success":
            reason(report, f"job {name!r}: conclusion {job.get('conclusion')!r}, not success")
        if name == JOB:
            producer = job
    if producer is None:
        return
    job = producer
    report.update(run_attempt=job.get("run_attempt"), job_id=job.get("id"))
    (evidence / "job.json").write_text(json.dumps(job) + "\n")
    artifacts = api_list(f"actions/runs/{run['id']}/artifacts?per_page=100", "artifacts")

    def download(name):
        matches = [artifact for artifact in artifacts if artifact.get("name") == name]
        if len(matches) != 1:
            raise ci.Refused(f"needed artifact {name!r}: expected one, found {len(matches)}")
        if matches[0].get("expired") is not False:
            raise ci.Refused(f"needed artifact {name!r} is expired or has no expiry state")
        gh("run", "download", str(run["id"]), "-R", REPOSITORY, "-n", name, "-D", str(evidence / name))

    guarded(report, "download", download, "bazel-reached")
    for unit in specification["units"]:
        for leg in selected_plan(evidence, unit, report):
            guarded(report, "download", download, ci.artifact_prefix(f"{BAZEL_JOB}/{unit}") + f"-{leg}")
    if specification["forced"]:
        identifier = guarded(report, "job check_run_url", check_run_id, job)
        if identifier is not None:
            guarded(report, "download", download, f"go-test-events-{identifier}")
    judge(evidence, specification, report)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("check", choices=CHECKS)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--head", help="40 lowercase hexadecimal digits of the pull-request head")
    mode.add_argument("--offline", type=Path, help="judge an existing evidence directory without GitHub")
    parser.add_argument("--run", help="use this ci.yaml pull-request run instead of the newest matching run")
    parser.add_argument("--evidence", type=Path, help="keep downloads in this new or empty directory")
    args = parser.parse_args()
    if args.offline is not None and (args.run is not None or args.evidence is not None):
        parser.error("--offline cannot be used with --run or --evidence")
    if args.head is not None and not re.fullmatch(r"[0-9a-f]{40}", args.head):
        parser.error("--head must contain 40 lowercase hexadecimal digits")
    if args.run is not None:
        try:
            positive_id(args.run)
        except ValueError as error:
            parser.error(str(error))
    specification = CHECKS[args.check]
    report = {"check": args.check, "proof": specification["proof"], "head": args.head,
              "run_id": args.run, "run_attempt": None, "job_id": None, "evidence_dir": None,
              "units": {}, "populations": [], "forced_order": {"steps": [], "bindings": []},
              "state": "refused", "reasons": []}
    try:
        if args.offline is not None:
            evidence = args.offline.resolve()
            report["evidence_dir"] = str(evidence)
            judge(evidence, specification, report)
        else:
            evidence = args.evidence
            if evidence is None:
                evidence = Path(tempfile.mkdtemp(
                    prefix="writer-hold-proofs-", dir=os.environ.get("TMPDIR") or "/legion/scratch/tmp"))
            evidence = evidence.resolve()
            report["evidence_dir"] = str(evidence)
            print(f"Evidence directory: {evidence}", file=sys.stderr)
            if evidence.exists() and (not evidence.is_dir() or any(evidence.iterdir())):
                raise ci.Refused(f"--evidence must be a new or empty directory: {evidence}")
            evidence.mkdir(parents=True, exist_ok=True)
            online(args, evidence, specification, report)
    except Exception as error:
        # A reader fault never leaves a successful or traceback-only verdict.
        reason(report, f"{type(error).__name__}: {error}")
    if not report["reasons"]:
        report["state"] = "proven"
    print(json.dumps(report, sort_keys=True))
    summary = (f"{args.check} at {report['head']} in run {report['run_id']} "
               f"attempt {report['run_attempt']}: {report['state']}")
    if report["reasons"]:
        summary += ": " + "; ".join(report["reasons"])
    print(summary, file=sys.stderr)
    return 0 if report["state"] == "proven" else 1


if __name__ == "__main__":
    sys.exit(main())
