#!/usr/bin/env python3
"""Read writer-hold CI evidence for one pull-request head, online or offline.

The reader uses ci.yaml's configured plan, bound Bazel invocations, terminal BEP
results, test.xml reports and test.log files. A runner manifest binds concurrent
forced-order Go event files to their commands, hashes and execution intervals.

writer-hold requires four executed Bazel targets, five error-path tests in both
the native and 2.15.1 wrapper reports, and five forced-order rows on each server.
runtime-exclusion requires the runtime parent and 26 version/case rows exactly
once, with no unknown runtime rows, plus the five native error-path tests.
streams-operator-made requires the writer-hold unit's executed race results and
the linked server's census-barrier row. Both forced-order checks require all three
profiles to succeed in one completed step, with no failed, skipped or cached events.
Required Bazel targets must contain no testcase failure, error or skip, and no
Go SKIP log line.
Every planned Bazel result must be executed, not cached, with race=true and no
test-name filter. The native writer and wrapper each require shards 1 through 4
in one run and attempt. Exit 0 is the only pass.
Offline results are parser-only diagnostics, never live CI proof.
"""

import argparse
from collections import Counter, defaultdict
from datetime import datetime
import hashlib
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
JOB = "envoy-infra-hold / envoy-infra-hold"
BAZEL_JOB = "envoy-infra-hold"
RUNTIME_UNIT = "runtime-exclusion"
WRITER = "//packages/envoy/infra/writerhold:writerhold_test"
WRAPPER = "//packages/envoy/infra/writerhold:writerhold_buckets_2151_race_test"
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
FORCED_STEP = "Forced-order tests of the writer hold on all hooked nats-server versions"
FORCED_STEPS = {
    profile: ["packages/envoy/scripts/forced-order.sh", "-C", "packages/envoy/infra"]
    + ([] if profile == "linked" else ["-server", profile])
    + ["./writerhold/", "./streams/"]
    for profile in ("linked", "2.15.1", "2.10.29")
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
    message = " ".join(str(message).splitlines())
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
    selected = guarded(
        report, f"{unit} configured plan", ci.selected_plan,
        f"{BAZEL_JOB}/{unit}", evidence / "configured-plan" / "configured-plan.json",
        report["head"], positive_id(report["run_id"]), report["current_run_attempt"],
    )
    if selected is not None:
        _, state, reasons, _, _, _ = selected
        for message in reasons:
            reason(report, message)
        if state != "planned":
            reason(report, f"{unit} was not planned at this head: a head without its results has no pass")
    return selected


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
    for label in set(results) & set(REQUIRED_SHARDS):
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
    if DRIVER in results:
        identities = [identity for identity, _ in results[DRIVER]]
        # Raw BEP result coordinates are one-based even for an unsharded target.
        if len(identities) != 1 or any(
                type(identity.get(key)) is not int or identity[key] != value
                for identity in identities for key, value in (("run", 1), ("attempt", 1), ("shard", 1))):
            reason(report, f"{DRIVER}: expected one unsharded result in run 1 attempt 1, found {identities}")
        for event in events:
            if event.get("id", {}).get("testSummary", {}).get("label") == DRIVER:
                count = event.get("testSummary", {}).get("shardCount")
                if count is not None and (type(count) is not int or count != 1):
                    reason(report, f"{DRIVER}: expected no Bazel sharding, found summary shardCount {count}")
    return {"race_options": race, "required_shards": coverage}


def judge_units(evidence, specification, report):
    observed = {kind: defaultdict(lambda: defaultdict(Counter)) for kind in ("xml", "logs")}
    for unit, required in specification["units"].items():
        selected = selected_plan(evidence, unit, report)
        if selected is None:
            continue
        plan, state, _, profile, plan_attempt, plan_sha256 = selected
        unit_report = {"planned_legs": sorted(plan), "legs": {}, "required_targets": list(required),
                       "state": state, "profile": profile, "plan_run_attempt": plan_attempt,
                       "plan_sha256": plan_sha256}
        report["units"][unit] = unit_report
        missing = ci.required_missing(plan, required)
        if missing:
            reason(report, f"{unit}: configured plan omits required targets: {', '.join(sorted(missing))}")
        seen = set()
        for leg, planned in sorted(plan.items()):
            folder = evidence / (ci.artifact_prefix(f"{BAZEL_JOB}/{unit}") + f"-{leg}")
            leg_report = {"planned": sorted(planned["labels"]), "targets": [], "results": []}
            unit_report["legs"][str(leg)] = leg_report
            if not folder.is_dir():
                reason(report, f"{unit} planned leg {leg}: missing artifact folder {folder}")
                continue
            evaluated = guarded(
                report, f"{unit} leg {leg}", ci.evaluate_leg, folder, planned,
                report["head"], positive_id(report["run_id"]), plan_attempt,
                report["current_run_attempt"], plan_sha256,
            )
            if evaluated is None:
                continue
            rows, events, results, provenance = evaluated
            leg_report.update(targets=sorted(results), results=rows, provenance=provenance)
            if provenance["run_attempt"] != positive_id(report["run_attempt"]):
                reason(report, f"{unit} leg {leg}: invocation attempt {provenance['run_attempt']} "
                       f"differs from producer job attempt {report['run_attempt']}")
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


def read_forced_events(path, receipt, step_bounds):
    body = path.read_bytes()
    if hashlib.sha256(body).hexdigest() != receipt["events"][0]["sha256"]:
        raise ci.Refused("forced-order event file SHA256 differs from its receipt")
    start, end = timestamp_ns(receipt["started_at"]), timestamp_ns(receipt["completed_at"])
    counts, packages, times = defaultdict(Counter), set(), []
    for number, line in enumerate(body.decode("utf-8").splitlines(), 1):
        if not line.strip():
            continue
        event = json.loads(line)
        package, test, action = event["Package"], event.get("Test"), event["Action"]
        if package not in (WRITER_PACKAGE, STREAMS_PACKAGE):
            raise ci.Refused(f"line {number}: unexpected Go package {package!r}")
        if test is not None and (not isinstance(test, str) or not test):
            raise ci.Refused(f"line {number}: invalid Go test name {test!r}")
        if action not in ("start", "run", "pause", "cont", "pass", "bench", "output", "fail", "skip"):
            raise ci.Refused(f"line {number}: unknown Go event action {action!r}")
        time = timestamp_ns(event["Time"])
        if not start <= time <= end:
            raise ci.Refused(f"line {number}: Go event time is outside its invocation")
        if not step_bounds[0] <= time <= step_bounds[1]:
            raise ci.Refused(f"line {number}: Go event time is outside the workflow step")
        if action in ("fail", "skip"):
            raise ci.Refused(f"line {number}: {package}/{test or '(package)'} has a {action} event")
        if event.get("Cached") is True or (
                action == "output" and test is None
                and re.match(r"^ok\s+" + re.escape(package) + r"\s+\(cached\)(?:\s|$)", event.get("Output", ""))):
            raise ci.Refused(f"line {number}: cached Go events cannot prove execution")
        counts[(package, test)][action] += 1
        packages.add(package)
        times.append(time)
    if packages != {WRITER_PACKAGE, STREAMS_PACKAGE}:
        raise ci.Refused("forced-order events must contain both commanded Go packages")
    for package in sorted(packages):
        row = counts[(package, None)]
        if row["start"] != 1 or row["pass"] != 1:
            raise ci.Refused(f"{package}: expected one package start and pass, found {dict(row)}")
        if not any(owner == package and test is not None and "/" not in test for owner, test in counts):
            raise ci.Refused(f"{package}: forced-order events contain no top-level test")
    for (package, test), row in counts.items():
        if test is not None and (row["run"] != 1 or row["pass"] != 1):
            raise ci.Refused(f"{package}/{test}: expected one run and pass, found {dict(row)}")
    return {
        "file": str(path), "step": FORCED_STEP, "version": receipt["profile"],
        "event_count": len(times), "first_event_ns": min(times), "last_event_ns": max(times),
        "rows": [
            {"package": package, "test": test,
             **{action: row[action] for action in ("run", "pass", "fail", "skip")}}
            for (package, test), row in sorted(counts.items(), key=lambda item: (item[0][0], item[0][1] or ""))
            if test is not None
        ],
    }


def judge_forced(evidence, job, specification, report):
    matches = [step for step in job["steps"] if step.get("name") == FORCED_STEP]
    if len(matches) != 1:
        raise ci.Refused(f"forced-order step {FORCED_STEP!r}: expected one step, found {len(matches)}")
    step = matches[0]
    step_report = {"step": FORCED_STEP, "status": step.get("status"),
                   "conclusion": step.get("conclusion"), "files": []}
    report["forced_order"]["steps"].append(step_report)
    if step.get("status") != "completed" or step.get("conclusion") != "success":
        raise ci.Refused("forced-order workflow step must be completed and successful")
    step_start, step_end = timestamp_ns(step["started_at"]), timestamp_ns(step["completed_at"])
    if step_start > step_end:
        raise ci.Refused("forced-order workflow step ends before it starts")
    # GitHub's second-resolution completion time includes that entire final second.
    if re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ", step["completed_at"]):
        step_end += 999_999_999
    directory = evidence / f"go-test-events-{check_run_id(job)}"
    manifest_path = directory / "writer-hold-forced-order.json"
    manifest = ci.read_json(manifest_path)
    if not isinstance(manifest, dict) or set(manifest) != {"schema", "head", "run_id", "run_attempt", "invocations"}:
        raise ci.Refused("forced-order manifest fields do not match schema 1")
    if (type(manifest["schema"]) is not int or manifest["schema"] != 1
            or manifest["head"] != report["head"]
            or manifest["run_id"] != positive_id(report["run_id"])
            or manifest["run_attempt"] != positive_id(job["run_attempt"])):
        raise ci.Refused("forced-order manifest belongs to another schema, head, run or producer attempt")
    invocations = manifest["invocations"]
    if not isinstance(invocations, list) or len(invocations) != len(FORCED_STEPS):
        raise ci.Refused("forced-order manifest must contain exactly three invocations")
    profiles, owned, bindings = set(), set(), {profile: [] for profile in FORCED_STEPS}
    digests = set()
    for receipt in invocations:
        if not isinstance(receipt, dict) or set(receipt) != {
                "profile", "argv", "started_at", "completed_at", "exit_code", "events"}:
            raise ci.Refused("forced-order invocation fields do not match the receipt contract")
        profile = receipt["profile"]
        if not isinstance(profile, str) or profile not in FORCED_STEPS or profile in profiles:
            raise ci.Refused(f"forced-order invocation has an unknown or duplicate profile {profile!r}")
        profiles.add(profile)
        if receipt["argv"] != FORCED_STEPS[profile]:
            raise ci.Refused(f"forced-order {profile}: argv differs from the required command")
        if type(receipt["exit_code"]) is not int or receipt["exit_code"] != 0:
            raise ci.Refused(f"forced-order {profile}: child exit_code is not 0")
        for field in ("started_at", "completed_at"):
            if not isinstance(receipt[field], str) or not receipt[field].endswith(("Z", "+00:00")):
                raise ci.Refused(f"forced-order {profile}: {field} must be an RFC3339 UTC timestamp")
        start, end = timestamp_ns(receipt["started_at"]), timestamp_ns(receipt["completed_at"])
        if not step_start <= start <= end <= step_end:
            raise ci.Refused(f"forced-order {profile}: invocation is outside the workflow step")
        files = receipt["events"]
        if not isinstance(files, list) or len(files) != 1:
            raise ci.Refused(f"forced-order {profile}: expected exactly one Go event file")
        item = files[0]
        if not isinstance(item, dict) or set(item) != {"file", "sha256"}:
            raise ci.Refused(f"forced-order {profile}: event binding must contain file and sha256")
        filename, digest = item["file"], item["sha256"]
        if not isinstance(filename, str) or not re.fullmatch(r"forced-order-[A-Za-z0-9]{6}\.jsonl", filename):
            raise ci.Refused(f"forced-order {profile}: invalid flat event filename {filename!r}")
        if not isinstance(digest, str) or not re.fullmatch(r"[0-9a-f]{64}", digest):
            raise ci.Refused(f"forced-order {profile}: invalid event SHA256")
        if filename in owned:
            raise ci.Refused(f"forced-order event file {filename!r} belongs to more than one invocation")
        if digest in digests:
            raise ci.Refused("forced-order invocations reuse the same event content")
        digests.add(digest)
        owned.add(filename)
        path = directory / filename
        if path.is_symlink() or not path.is_file():
            raise ci.Refused(f"forced-order {profile}: missing regular event file {filename!r}")
        file_report = guarded(report, str(path), read_forced_events, path, receipt, (step_start, step_end))
        if file_report is not None:
            report["forced_order"]["bindings"].append(file_report)
            bindings[profile].append(file_report)
        step_report["files"].append(filename)
    actual = {str(path.relative_to(directory)) for path in directory.rglob("forced-order-*.jsonl")}
    if actual != owned:
        reason(report, f"forced-order event inventory differs from receipts: "
               f"unowned={sorted(actual - owned)}, missing={sorted(owned - actual)}")
    for version, packages in specification["forced"].items():
        for package, names in packages.items():
            population = {"kind": "go-events", "version": version, "package": package,
                          "required": list(names), "found": {}}
            report["populations"].append(population)
            for name in names:
                rows = [row for file in bindings[version] for row in file["rows"]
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
    if report.get("requested_head") is not None and run.get("head_sha") != report["requested_head"]:
        reason(report, "run.json: head differs from the requested head")
    if report.get("requested_run_id") is not None and str(run.get("id")) != report["requested_run_id"]:
        reason(report, "run.json: id differs from the requested run")
    report.update(head=run.get("head_sha"), run_id=run.get("id"),
                  run_attempt=job.get("run_attempt"), job_id=job.get("id"))
    report["current_run_attempt"] = guarded(report, "run.json run_attempt", positive_id, run.get("run_attempt"))
    if not isinstance(report["head"], str) or not re.fullmatch(r"[0-9a-f]{40}", report["head"]):
        reason(report, "run.json: head_sha must contain 40 lowercase hexadecimal digits")
    if run.get("path") != WORKFLOW or run.get("event") != "pull_request":
        reason(report, "run.json: expected a ci.yaml pull_request run")
    if run.get("status") != "completed":
        reason(report, "run.json: the workflow run is not completed")
    if job.get("name") != JOB:
        reason(report, f"job.json: expected job {JOB!r}, found {job.get('name')!r}")
    if job.get("head_sha") != report["head"] or job.get("run_id") != report["run_id"]:
        reason(report, "job.json: job head or run id differs from run.json")
    if job.get("status") != "completed" or job.get("conclusion") != "success":
        reason(report, f"job {JOB!r}: expected completed/success, "
               f"found {job.get('status')!r}/{job.get('conclusion')!r}")
    run_id = guarded(report, "run.json id", positive_id, report["run_id"])
    attempt = guarded(report, "job.json run_attempt", positive_id, report["run_attempt"])
    guarded(report, "job.json id", positive_id, report["job_id"])
    current_attempt = report["current_run_attempt"]
    if run_id is not None and attempt is not None and current_attempt is not None:
        if int(attempt) > int(current_attempt):
            reason(report, "job.json: producer attempt is later than the current run attempt")
        judge_units(evidence, specification, report)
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
    identifier = positive_id(max(runs, key=lambda item: int(item["id"]))["id"])
    report["requested_run_id"] = identifier
    run = json.loads(gh("api", f"repos/{REPOSITORY}/actions/runs/{identifier}"))
    if (run.get("head_sha") != args.head or positive_id(run.get("id")) != identifier
            or run.get("path") != WORKFLOW or run.get("event") != "pull_request"):
        raise ci.Refused("downloaded run metadata differs from the requested head, run or workflow")
    report.update(head=args.head, run_id=run["id"],
                  current_run_attempt=positive_id(run["run_attempt"]))
    (evidence / "run.json").write_text(json.dumps(run) + "\n")
    jobs = api_list(f"actions/runs/{identifier}/jobs?filter=latest&per_page=100", "jobs")
    producer = None
    for name in ("changes", JOB):
        matches = [job for job in jobs if job.get("name") == name]
        if len(matches) != 1:
            reason(report, f"expected one job {name!r}, found {len(matches)}")
            continue
        job = matches[0]
        if job.get("head_sha") != args.head or positive_id(job.get("run_id")) != identifier:
            raise ci.Refused(f"job {name!r} belongs to another head or run")
        if int(positive_id(job["run_attempt"])) > int(report["current_run_attempt"]):
            raise ci.Refused(f"job {name!r} belongs to a later attempt")
        if job.get("status") != "completed" or job.get("conclusion") != "success":
            reason(report, f"job {name!r}: expected completed/success, "
                   f"found {job.get('status')!r}/{job.get('conclusion')!r}")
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
        artifact = matches[0]
        if artifact.get("expired") is not False:
            raise ci.Refused(f"needed artifact {name!r} is expired or has no expiry state")
        producing_run = artifact.get("workflow_run", {})
        if positive_id(producing_run.get("id")) != identifier or producing_run.get("head_sha") != args.head:
            raise ci.Refused(f"needed artifact {name!r} belongs to another head or run")
        gh("run", "download", identifier, "-R", REPOSITORY, "-n", name, "-D", str(evidence / name))

    guarded(report, "download", download, "configured-plan")
    for unit in specification["units"]:
        selected = selected_plan(evidence, unit, report)
        if selected is not None:
            for leg in selected[0]:
                guarded(report, "download", download, ci.artifact_prefix(f"{BAZEL_JOB}/{unit}") + f"-{leg}")
    if specification["forced"]:
        event_identifier = guarded(report, "job check_run_url", check_run_id, job)
        if event_identifier is not None:
            guarded(report, "download", download, f"go-test-events-{event_identifier}")
    judge(evidence, specification, report)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("check", choices=CHECKS)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--head", help="40 lowercase hexadecimal digits of the pull-request head")
    mode.add_argument("--offline", type=Path, help="parse retained evidence only, never establish live CI proof")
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
              "run_id": args.run, "run_attempt": None, "current_run_attempt": None,
              "requested_head": args.head, "requested_run_id": args.run,
              "mode": "parser-only" if args.offline is not None else "live-ci",
              "live_ci_proof": False, "job_id": None, "evidence_dir": None,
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
            if evidence.exists() and (not evidence.is_dir() or any(evidence.iterdir())):
                raise ci.Refused(f"--evidence must be a new or empty directory: {evidence}")
            evidence.mkdir(parents=True, exist_ok=True)
            online(args, evidence, specification, report)
    except Exception as error:
        # A reader fault never leaves a successful or traceback-only verdict.
        reason(report, f"{type(error).__name__}: {error}")
    if not report["reasons"]:
        report["state"] = "parser-passed" if args.offline is not None else "proven"
        report["live_ci_proof"] = args.offline is None
    print(json.dumps(report, sort_keys=True))
    summary = (f"{args.check} at {report['head']} in run {report['run_id']} "
               f"attempt {report['run_attempt']}: {report['state']} ({report['mode']})")
    if report["reasons"]:
        summary += ": " + "; ".join(report["reasons"])
    print(" ".join(summary.splitlines()), file=sys.stderr)
    return 0 if not report["reasons"] else 1


if __name__ == "__main__":
    sys.exit(main())
