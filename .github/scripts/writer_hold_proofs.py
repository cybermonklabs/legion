#!/usr/bin/env python3
"""Read writer-hold CI evidence for one pull-request head, online or offline.

This docstring is the one statement of what the reader reads, binds and
refuses; packages/envoy/infra/writerhold/README.md says how to run it.

Online mode reads only a pull_request run of ci.yaml whose head_sha is --head
and whose changes job's event-fields artifact (event-fields.json, the event
ci.yaml recorded) names pull request PULL_REQUEST with head repository
REPOSITORY: the newest such run, or the one --run names. It refuses every
other run at that head, one whose artifact is missing or unreadable or names
another event, pull request or head repository, and lists each, with why,
under refused_runs. A head_sha alone does not name the pull request: another
pull request whose head is the same commit runs ci.yaml on a test merge into
its own base. Both modes refuse evidence whose event-fields names any other.

Online mode keeps what it reads in the --evidence directory, or in a new
writer-hold-proofs-* directory that tempfile makes: run.json, jobs.json (the
latest jobs API array), artifacts.json, merge-commit.json (GitHub's record of
the run's test merge commit), event-fields/, configured-plan/
(configured-plan.json and its digest-bound label files), each selected leg's
bazel-bep-envoy-infra-hold-<unit>-<leg>/ and, where the check requires it, the
forced-order leg's go-test-events-<check-run-id>/. --offline reads that layout
with no GitHub read; its result is a parser diagnostic, never live CI proof.

On a pull_request run, GITHUB_SHA is GitHub's test merge of the pull request's
head into its base, not the head. CI stamps that merge commit on the configured
plan (its head) and on each Bazel leg's invocation.json, so the reader binds
those receipts to it once merge-commit.json names the plan's head with exactly
two parents, the second the run's head_sha. The first parent must equal the
plan's ci_base_sha. That is a consistency check, not a proof of the base: the
changes job takes ci_base_sha from this same merge's first parent
(.github/scripts/edited-migrations-base.sh), so the check shows only that the
plan and the record describe one merge; whose base it is follows from the run
binding above. The run, its jobs, its artifacts and the forced-order manifest,
whose step records the pull request's head, bind to the run's head_sha.

Each configured unit/leg binds to its own successful matrix job, that job's
attempt and interval, and the leg's artifact creation and native Bazel
invocation times. Every producer job of a proof, each Bazel leg and the
forced-order leg, must belong to the run's current attempt. Only changes, whose
configured plan a later attempt of the same run reuses, may belong to an
earlier attempt. So a rerun of failed jobs alone gives no proof while a
producer of that proof stays at an earlier attempt: rerun those producers with
the failed ones, or the whole run. The configured-plan and event-fields
artifacts belong to changes; forced-order events belong only to the
forced-order leg's check run.

Every planned Bazel result must be executed, not cached, with rules_go
race=true and no test-name filter, and a required target must report no
testcase failure, error or skip and no Go SKIP log line. The native writer and
the 2.15.3 wrapper (REQUIRED_SHARDS) each need shards 1 through 4 in one run
and attempt; every other target needs one unsharded result.
writer-hold needs its four targets, the five ERROR_PATH_TESTS in both the
native writer's test.xml and the wrapper's test.log, and the five
FORCED_WRITER_TESTS rows on each forced-order profile.
runtime-exclusion needs the driver's TestRuntimeExclusion parent and its 26
version/case rows exactly once, with no other runtime row, plus the five
ERROR_PATH_TESTS in the native writer's test.xml: a driver-only run is
insufficient.
streams-operator-made needs the writer-hold unit's executed race results and
the linked profile's census-barrier row; it adds no target of its own and
replaces no package's own suite.
A head whose change reaches none of a check's required targets has no result.

The forced-order leg's runner, .github/scripts/writer_hold_forced_order.py,
records its three commands (FORCED_STEPS) in writer-hold-forced-order.json:
the pull request's head, the run and attempt, and for each invocation its argv,
child exit code, UTC start and completion, and one flat forced-order-XXXXXX.jsonl
event file with its SHA256. Each forced-order check needs all three invocations
inside the leg's one completed, successful step, each with exit 0 and its
exact argv, every Go event inside its invocation and the step, no failed,
skipped or cached event of any test, and each event file owned by one receipt.

The verdict is one JSON object on standard output and a one-line summary on
standard error. Exit 0 is the only pass: state proven with live_ci_proof true
online, parser-passed offline. Any missing, duplicate, mixed, failed, skipped,
cached or unbound result exits 1.
"""

import argparse
from collections import Counter, defaultdict
from datetime import datetime
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from urllib.parse import urlparse
import xml.etree.ElementTree as ET

sys.dont_write_bytecode = True
import ci_unit_results as ci  # noqa: E402
from writer_hold_forced_order import FORCED_STEPS  # noqa: E402


REPOSITORY = "cybermonklabs/legion"
PULL_REQUEST = 6707
WORKFLOW = ".github/workflows/ci.yaml"
PLAN = Path("configured-plan", "configured-plan.json")
MERGE_COMMIT = "merge-commit.json"
EVENT_FIELDS = "event-fields"
JOB_PREFIX = "envoy-infra-hold / envoy-infra-hold (leg "
FORCED_JOB = JOB_PREFIX + "forced-order)"
BAZEL_JOB = "envoy-infra-hold"
RUNTIME_UNIT = "runtime-exclusion"
WRITER = "//packages/envoy/infra/writerhold:writerhold_test"
WRAPPER = "//packages/envoy/infra/writerhold:writerhold_buckets_2153_race_test"
REQUIRED_SHARDS = {WRITER: 4, WRAPPER: 4}
PROOF_POLICY = ci.Proof("writer hold reader", "writer hold checks", "", {}, True, [])
DRIVER = "//packages/envoy/infra/writerhold/holdnative/holddriver:holddriver_test"
# The shardCount each target's Bazel summary must report: the driver runs unsharded.
SUMMARY_SHARDS = {**REQUIRED_SHARDS, DRIVER: 1}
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


def unique_job(jobs, name):
    if not isinstance(jobs, list):
        raise ci.Refused("jobs.json: expected the latest jobs API array")
    matches = [job for job in jobs if job.get("name") == name]
    if len(matches) != 1:
        raise ci.Refused(f"expected one job {name!r}, found {len(matches)}")
    job = matches[0]
    for field, value in (("id", positive_id(job["id"])), ("check_run_url", job["check_run_url"])):
        if sum(str(other.get(field)) == str(value) for other in jobs) != 1:
            raise ci.Refused(f"{name}: duplicate producer {field} {value!r}")
    check_run_id(job)
    return job


def validate_job(job, name, head, run_id, current_attempt):
    """Check a job unique_job already selected by name and producer id, at any attempt up to the
    current one: the changes job's configured plan may come from an earlier attempt."""
    if job.get("head_sha") != head or positive_id(job.get("run_id")) != positive_id(run_id):
        raise ci.Refused(f"{name}: producer belongs to another head or run")
    attempt = positive_id(job["run_attempt"])
    if int(attempt) > int(positive_id(current_attempt)):
        raise ci.Refused(f"{name}: producer attempt is later than the current run attempt")
    if job.get("status") != "completed" or job.get("conclusion") != "success":
        raise ci.Refused(f"{name}: expected completed/success, found "
                         f"{job.get('status')!r}/{job.get('conclusion')!r}")
    job_bounds(job)


def validate_producer(job, name, head, run_id, current_attempt):
    """validate_job for a proof's producer, which must belong to the run's current attempt.

    A rerun of failed jobs leaves the jobs it did not rerun at their earlier attempt; this check
    keeps one proof from joining the results of two attempts."""
    validate_job(job, name, head, run_id, current_attempt)
    attempt, current = positive_id(job["run_attempt"]), positive_id(current_attempt)
    if attempt != current:
        raise ci.Refused(f"{name}: producer attempt {attempt} is earlier than the current run attempt {current}")


def planned_job_name(unit, leg, planned):
    """Name the producer from the selected plan entry's executor coordinates, not from artifacts."""
    if type(leg) is not int or leg < 1 or (unit == RUNTIME_UNIT and leg != 1):
        raise ci.Refused(f"{unit} leg {leg!r}: invalid configured leg")
    coordinate = RUNTIME_UNIT if unit == RUNTIME_UNIT and leg == 1 else leg
    if (planned["job"] != BAZEL_JOB
            or planned["matrix"] != {"leg": coordinate}
            or type(planned["matrix"]["leg"]) is not type(coordinate)
            or unit not in ("writer-hold", RUNTIME_UNIT)):
        raise ci.Refused(f"{unit} leg {leg}: executor differs from the hold matrix contract")
    return JOB_PREFIX + str(coordinate) + ")"


def job_bounds(job):
    start, end = timestamp_ns(job["started_at"]), timestamp_ns(job["completed_at"])
    if start > end:
        raise ci.Refused(f"{job['name']}: producer ends before it starts")
    return start, end


def artifact_binding(evidence, name, job, head, run_id, report, require_directory=True):
    artifacts = ci.read_json(evidence / "artifacts.json")
    matches = [artifact for artifact in artifacts if artifact.get("name") == name]
    if len(matches) != 1:
        raise ci.Refused(f"needed artifact {name!r}: expected one, found {len(matches)}")
    artifact = matches[0]
    positive_id(artifact["id"])
    workflow = artifact.get("workflow_run", {})
    if (artifact.get("expired") is not False or positive_id(workflow.get("id")) != positive_id(run_id)
            or workflow.get("head_sha") != head):
        raise ci.Refused(f"{name}: expired artifact or artifact run/head differs from requested run/head")
    start, end = job_bounds(job)
    if not start <= timestamp_ns(artifact["created_at"]) <= end:
        raise ci.Refused(f"{name}: artifact creation is outside exact job/attempt "
                         f"{job['id']}/{job['run_attempt']}")
    report["bindings"][name] = {
        "artifact": artifact, "job_id": job["id"], "job": job["name"],
        "check_run_id": check_run_id(job), "run_attempt": job["run_attempt"],
    }
    folder = evidence / name
    if require_directory and not folder.is_dir():
        raise ci.Refused(f"{name}: missing downloaded artifact directory")
    return folder


def bep_time(payload, timestamp, millis):
    values = []
    if timestamp in payload:
        values.append(timestamp_ns(payload[timestamp]))
    if millis in payload:
        value = payload[millis]
        if type(value) not in (str, int) or not re.fullmatch(r"[0-9]+", str(value)):
            raise ci.Refused(f"{millis}: expected nonnegative integer milliseconds")
        values.append(int(value) * 1_000_000)
    if not values or any(value // 1_000_000 != values[0] // 1_000_000 for value in values):
        raise ci.Refused(f"missing or inconsistent native BEP {timestamp}/{millis}")
    return values[0]


def bind_bazel_invocation(events, results, invocation, job):
    if invocation["run_attempt"] != positive_id(job["run_attempt"]):
        raise ci.Refused(f"invocation attempt {invocation['run_attempt']} differs from "
                         f"producer job attempt {job['run_attempt']}")
    start = bep_time(next(event["started"] for event in events if "started" in event),
                     "startTime", "startTimeMillis")
    end = bep_time(next(event["finished"] for event in events if "buildFinished" in event["id"]),
                   "finishTime", "finishTimeMillis")
    job_start, job_end = job_bounds(job)
    if not job_start <= start <= end <= job_end:
        raise ci.Refused("native Bazel invocation is outside its exact producer interval")
    for label, entries in results.items():
        for identity, payload in entries:
            # Cached build-unit reports describe the original execution, not this invocation.
            if ci.execution(payload) != "executed":
                continue
            result_start = bep_time(payload, "testAttemptStart", "testAttemptStartMillisEpoch")
            duration = payload.get("testAttemptDuration")
            if duration is not None:
                match = re.fullmatch(r"([0-9]+)(?:\.([0-9]{1,9}))?s", duration)
                if match is None:
                    raise ci.Refused(f"{label}: invalid native BEP testAttemptDuration")
                elapsed = int(match[1]) * 1_000_000_000 + int((match[2] or "").ljust(9, "0"))
            else:
                elapsed = bep_time(payload, "testAttemptDuration", "testAttemptDurationMillis")
            if not start <= result_start <= result_start + elapsed <= end:
                raise ci.Refused(f"{result_source(label, identity)}: executed result is outside its invocation")
    return {"started_ns": start, "completed_ns": end, "job_id": job["id"],
            "run_attempt": job["run_attempt"]}


def plan_commit(plan, field):
    value = plan.get(field) if isinstance(plan, dict) else None
    if not isinstance(value, str) or not re.fullmatch(r"[0-9a-f]{40}", value):
        raise ci.Refused(f"configured plan: {field} must contain 40 lowercase hexadecimal digits, found {value!r}")
    return value


def fetch_merge_commit(evidence):
    """Keep GitHub's record of the commit the configured plan names as its head in MERGE_COMMIT,
    which prove_merge_commit reads in both modes."""
    commit = plan_commit(ci.read_json(evidence / PLAN), "head")
    # Only the sha and parents count; per_page=1 keeps one file of the commit's diff, not 300.
    (evidence / MERGE_COMMIT).write_text(gh("api", f"repos/{REPOSITORY}/commits/{commit}?per_page=1"))


def event_fields_refusal(folder):
    """None when folder's event-fields.json, the event ci.yaml's changes job recorded, names a
    pull_request event of PULL_REQUEST with head repository REPOSITORY; otherwise what it names.

    A run's head_sha does not name its pull request: another pull request whose head is the same
    commit runs ci.yaml on a test merge into its own base, and every other receipt binds to that
    run as well as to this pull request's."""
    try:
        fields = ci.read_json(folder / "event-fields.json")
        event, pull = fields["event_name"], fields["pull_request"]
        named = None if pull is None else (pull["number"], pull["head"]["repo"]["full_name"])
    except (OSError, ValueError, KeyError, TypeError) as error:
        return f"{EVENT_FIELDS} artifact is missing or unreadable: {type(error).__name__}: {error}"
    if event == "pull_request" and named == (PULL_REQUEST, REPOSITORY):
        return None
    what = ("no pull request" if named is None
            else f"pull request {named[0]!r} with head repository {named[1]!r}")
    return (f"{EVENT_FIELDS} names a {event!r} event of {what}, not pull request {PULL_REQUEST} "
            f"with head repository {REPOSITORY}")


def prove_merge_commit(evidence, head):
    """Return the commit a pull_request run's configured plan and Bazel invocations carry, once
    GitHub's record of it in MERGE_COMMIT names the plan's head with exactly two parents, the
    second head, the run's head_sha.

    The first parent must equal the plan's ci_base_sha, a consistency check: the changes job
    takes ci_base_sha from this same merge's first parent, so a difference means the plan and the
    record describe two merges. It proves nothing about the base; the run's event-fields binding
    says whose pull request, and so whose base, the merge is."""
    plan = ci.read_json(evidence / PLAN)
    commit, base = plan_commit(plan, "head"), plan_commit(plan, "ci_base_sha")
    try:
        record = ci.read_json(evidence / MERGE_COMMIT)
        sha, parents = record["sha"], [parent["sha"] for parent in record["parents"]]
    except (OSError, ValueError, KeyError, TypeError) as error:
        raise ci.Refused(f"{MERGE_COMMIT}: missing or malformed commit record: "
                         f"{type(error).__name__}: {error}") from error
    if sha != commit:
        raise ci.Refused(f"{MERGE_COMMIT}: records commit {sha!r}, not the configured plan's head {commit}")
    if len(parents) != 2:
        raise ci.Refused(f"merge commit {commit}: expected two parents, the configured plan's ci_base_sha "
                         f"then the run's head_sha, found {parents}")
    if parents[0] != base:
        raise ci.Refused(f"merge commit {commit}: first parent {parents[0]!r} differs from the configured "
                         f"plan's ci_base_sha {base}, which the changes job took from this merge's first "
                         f"parent, so the plan and the record describe two merges")
    if parents[1] != head:
        raise ci.Refused(f"merge commit {commit}: second parent {parents[1]!r} is not the run's head_sha {head}")
    return commit


def selected_plan(evidence, unit, report):
    selected = guarded(
        report, f"{unit} configured plan", ci.selected_plan,
        f"{BAZEL_JOB}/{unit}", evidence / PLAN,
        report["merge_commit"], positive_id(report["run_id"]), report["current_run_attempt"],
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
    """Read one result's own test.xml and test.log; False when either is unbound or reused."""
    source = result_source(label, identity)
    target_logs = Path("testlogs") / label[2:].replace(":", "/")
    used = observed.setdefault("reports", set())
    paths = {}
    for kind in ("test.xml", "test.log"):
        path = guarded(report, source, ci.report_path, folder, payload, kind, "Bazel", kind)
        if path is None:
            return False
        if not path.relative_to(folder).is_relative_to(target_logs) or path.resolve() in used:
            reason(report, f"{source}: {kind} is not a distinct report of this target/result: {path}")
            return False
        used.add(path.resolve())
        paths[kind] = path
    xml_path, log_path = paths["test.xml"], paths["test.log"]
    root = guarded(report, f"{source} {xml_path}", ET.parse, xml_path)
    if root is not None:
        for case in root.iter("testcase"):
            for tag in ("skipped", "failure", "error"):
                if case.find(tag) is not None:
                    reason(report, f"{source}: {tag} testcase {case.get('name')!r} in {xml_path}")
    if label in specification["xml"]:
        cases = guarded(report, f"{source} test.xml", ci.xml_cases, folder, payload)
        if cases is not None:
            exact_prefix = specification["exact_xml"].get(label)
            for name, passed in cases.items():
                observed["xml"][label][name]["passed" if passed else "failed"] += 1
                if exact_prefix and name.startswith(exact_prefix) and name not in specification["xml"][label]:
                    reason(report, f"{source}: unexpected runtime testcase {name!r} in {xml_path}")
    log_lines = guarded(report, f"{source} {log_path}", ci.lines, log_path)
    if log_lines is not None:
        for line in log_lines:
            if "--- SKIP:" in line:
                reason(report, f"{source}: {log_path}: {line!r}")
            if label in specification["logs"]:
                match = re.match(r"^--- PASS: (\S+) \(", line)
                if match:
                    observed["logs"][label][match[1]]["passed"] += 1
    return True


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
    for label in set(results) - set(REQUIRED_SHARDS):
        identities = [identity for identity, _ in results[label]]
        # Raw BEP result coordinates are one-based even for an unsharded target.
        if len(identities) != 1 or any(
                type(identity.get(key)) is not int or identity[key] != 1
                for identity in identities for key in ("run", "attempt", "shard")):
            reason(report, f"{label}: expected one unsharded result in run 1 attempt 1, found {identities}")
    for label in set(results) & set(SUMMARY_SHARDS):
        for event in events:
            if event.get("id", {}).get("testSummary", {}).get("label") == label:
                count = event.get("testSummary", {}).get("shardCount")
                if count is not None and (type(count) is not int or count != SUMMARY_SHARDS[label]):
                    reason(report, f"{label}: summary shardCount is {count!r}, expected {SUMMARY_SHARDS[label]}")
    return {"race_options": race, "required_shards": coverage}


def judge_units(evidence, jobs, specification, plan_attempt_expected, report):
    observed = {kind: defaultdict(lambda: defaultdict(Counter)) for kind in ("xml", "logs")}
    owners = {}
    for unit, required in specification["units"].items():
        selected = selected_plan(evidence, unit, report)
        if selected is None:
            continue
        plan, state, _, profile, plan_attempt, plan_sha256 = selected
        if plan_attempt != plan_attempt_expected:
            reason(report, f"{unit}: configured plan attempt differs from changes producer attempt")
        unit_report = {"planned_legs": sorted(plan), "legs": {}, "required_targets": list(required),
                       "state": state, "profile": profile, "plan_run_attempt": plan_attempt,
                       "plan_sha256": plan_sha256}
        report["units"][unit] = unit_report
        missing = ci.required_missing(plan, required)
        if missing:
            reason(report, f"{unit}: configured plan omits required targets: {', '.join(sorted(missing))}")
        seen = set()
        for leg, planned in sorted(plan.items()):
            name = ci.artifact_prefix(f"{BAZEL_JOB}/{unit}") + f"-{leg}"
            leg_report = {"planned": sorted(planned["labels"]), "targets": [], "results": []}
            for label in planned["labels"]:
                if label in owners:
                    reason(report, f"{label}: configured target repeats across unit/legs "
                           f"{owners[label]} and {unit}/{leg}")
                owners[label] = f"{unit}/{leg}"
            unit_report["legs"][str(leg)] = leg_report
            def read_producer():
                job_name = planned_job_name(unit, leg, planned)
                job = unique_job(jobs, job_name)
                validate_producer(job, job_name, report["head"], report["run_id"], report["current_run_attempt"])
                report["jobs"][job_name] = job
                return job
            producer = guarded(report, f"{unit} leg {leg} producer", read_producer)
            if producer is None:
                continue
            leg_report["job_id"] = producer["id"]
            folder = guarded(report, name, artifact_binding, evidence, name, producer,
                             report["head"], report["run_id"], report)
            if folder is None:
                continue
            evaluated = guarded(
                report, f"{unit} leg {leg}", ci.evaluate_leg, folder, planned,
                report["merge_commit"], positive_id(report["run_id"]), plan_attempt,
                report["current_run_attempt"], plan_sha256,
            )
            if evaluated is None:
                continue
            rows, events, results, provenance = evaluated
            leg_report.update(targets=sorted(results), results=rows, provenance=provenance)
            leg_report["interval"] = guarded(report, f"{unit} leg {leg} producer interval",
                bind_bazel_invocation, events, results, provenance, producer)
            leg_report["policy"] = guarded(report, f"{unit} leg {leg} policy",
                                           judge_leg_policy, events, results, required, report)
            seen.update(results)
            for label, entries in results.items():
                for identity, payload in entries:
                    state = ci.execution(payload)
                    if state != "executed":
                        reason(report, f"{result_source(label, identity)}: {state}, not executed")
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
                if passed + failed > 1:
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
    # The forced-order step records the pull request's head, not the test merge commit.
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
    run = ci.read_json(evidence / "run.json")
    jobs = ci.read_json(evidence / "jobs.json")
    if not isinstance(run, dict):
        raise ci.Refused("run.json: expected a JSON object")
    if report.get("requested_head") is not None and run.get("head_sha") != report["requested_head"]:
        reason(report, "run.json: head differs from the requested head")
    if report.get("requested_run_id") is not None and str(run.get("id")) != report["requested_run_id"]:
        reason(report, "run.json: id differs from the requested run")
    report.update(head=run.get("head_sha"), run_id=run.get("id"),
                  current_run_attempt=positive_id(run["run_attempt"]))
    if not isinstance(report["head"], str) or not re.fullmatch(r"[0-9a-f]{40}", report["head"]):
        raise ci.Refused("run.json: head_sha must contain 40 lowercase hexadecimal digits")
    positive_id(report["run_id"])
    if run.get("path") != WORKFLOW or run.get("event") != "pull_request":
        raise ci.Refused("run.json: expected a ci.yaml pull_request run")
    if run.get("status") != "completed":
        reason(report, "run.json: the workflow run is not completed")
    changes = unique_job(jobs, "changes")
    validate_job(changes, "changes", report["head"], report["run_id"], report["current_run_attempt"])
    report["jobs"]["changes"] = changes
    artifact_binding(evidence, "configured-plan", changes, report["head"], report["run_id"], report)
    refusal = event_fields_refusal(artifact_binding(evidence, EVENT_FIELDS, changes, report["head"],
                                                    report["run_id"], report))
    if refusal is not None:
        raise ci.Refused(refusal)
    report["merge_commit"] = prove_merge_commit(evidence, report["head"])
    judge_units(evidence, jobs, specification, positive_id(changes["run_attempt"]), report)
    if specification["forced"]:
        def forced():
            job = unique_job(jobs, FORCED_JOB)
            validate_producer(job, FORCED_JOB, report["head"], report["run_id"], report["current_run_attempt"])
            report["jobs"][FORCED_JOB] = job
            artifact_binding(evidence, f"go-test-events-{check_run_id(job)}", job,
                             report["head"], report["run_id"], report)
            judge_forced(evidence, job, specification, report)
        guarded(report, "forced-order evidence", forced)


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


def run_refusal(identifier, scratch):
    """event_fields_refusal of run identifier's event-fields artifact, downloaded under scratch."""
    folder = scratch / identifier
    try:
        gh("run", "download", identifier, "-R", REPOSITORY, "-n", EVENT_FIELDS, "-D", str(folder))
    except ci.Refused as error:
        return f"{EVENT_FIELDS} artifact is missing or unreadable: {error}"
    return event_fields_refusal(folder)


def online(args, evidence, specification, report):
    runs = api_list(f"actions/workflows/ci.yaml/runs?head_sha={args.head}&event=pull_request&per_page=100", "workflow_runs")
    runs = [run for run in runs if run.get("head_sha") == args.head
            and run.get("path") == WORKFLOW and run.get("event") == "pull_request"]
    if args.run:
        runs = [run for run in runs if str(run["id"]) == args.run]
    if not runs:
        raise ci.Refused(f"no ci.yaml pull_request run for head {args.head}"
                         + (f" matching --run {args.run}" if args.run else ""))
    with tempfile.TemporaryDirectory(prefix="candidate-runs-", dir=evidence) as scratch:
        for candidate in sorted(runs, key=lambda item: int(item["id"]), reverse=True):
            identifier = positive_id(candidate["id"])
            refusal = run_refusal(identifier, Path(scratch))
            if refusal is None:
                break
            report["refused_runs"].append(f"run {identifier}: {refusal}")
        else:
            raise ci.Refused(f"no ci.yaml pull_request run for head {args.head} is one of pull request "
                             f"{PULL_REQUEST}: " + "; ".join(report["refused_runs"]))
    report["requested_run_id"] = identifier
    run = json.loads(gh("api", f"repos/{REPOSITORY}/actions/runs/{identifier}"))
    if (run.get("head_sha") != args.head or positive_id(run.get("id")) != identifier
            or run.get("path") != WORKFLOW or run.get("event") != "pull_request"):
        raise ci.Refused("downloaded run metadata differs from the requested head, run or workflow")
    report.update(head=args.head, run_id=run["id"],
                  current_run_attempt=positive_id(run["run_attempt"]))
    (evidence / "run.json").write_text(json.dumps(run) + "\n")
    jobs = api_list(f"actions/runs/{identifier}/jobs?filter=latest&per_page=100", "jobs")
    (evidence / "jobs.json").write_text(json.dumps(jobs) + "\n")
    artifacts = api_list(f"actions/runs/{run['id']}/artifacts?per_page=100", "artifacts")
    (evidence / "artifacts.json").write_text(json.dumps(artifacts) + "\n")

    def download(name, job, validate=validate_producer):
        validate(job, job["name"], args.head, identifier, report["current_run_attempt"])
        artifact_binding(evidence, name, job, args.head, identifier, report, False)
        gh("run", "download", identifier, "-R", REPOSITORY, "-n", name, "-D", str(evidence / name))

    changes = unique_job(jobs, "changes")
    download("configured-plan", changes, validate_job)
    download(EVENT_FIELDS, changes, validate_job)
    fetch_merge_commit(evidence)
    report["merge_commit"] = prove_merge_commit(evidence, args.head)
    for unit in specification["units"]:
        selected = selected_plan(evidence, unit, report)
        if selected is not None:
            for leg, planned in selected[0].items():
                def download_leg():
                    job = unique_job(jobs, planned_job_name(unit, leg, planned))
                    download(ci.artifact_prefix(f"{BAZEL_JOB}/{unit}") + f"-{leg}", job)
                guarded(report, f"download {unit} leg {leg}", download_leg)
    if specification["forced"]:
        def download_forced():
            job = unique_job(jobs, FORCED_JOB)
            download(f"go-test-events-{check_run_id(job)}", job)
        guarded(report, "download forced-order", download_forced)
    judge(evidence, specification, report)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("check", choices=CHECKS)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--head", help="40 lowercase hexadecimal digits of the pull-request head")
    mode.add_argument("--offline", type=Path, help="parse retained evidence only, never establish live CI proof")
    parser.add_argument("--run", help=f"use this ci.yaml run of pull request {PULL_REQUEST} instead of the newest one")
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
              "run_id": args.run, "current_run_attempt": None, "merge_commit": None,
              "requested_head": args.head, "requested_run_id": args.run,
              "mode": "parser-only" if args.offline is not None else "live-ci",
              "live_ci_proof": False, "jobs": {}, "bindings": {}, "evidence_dir": None,
              "units": {}, "populations": [], "forced_order": {"steps": [], "bindings": []},
              "refused_runs": [], "state": "refused", "reasons": []}
    try:
        if args.offline is not None:
            evidence = args.offline.resolve()
            report["evidence_dir"] = str(evidence)
            judge(evidence, specification, report)
        else:
            evidence = args.evidence
            if evidence is None:
                evidence = Path(tempfile.mkdtemp(prefix="writer-hold-proofs-"))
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
               f"attempt {report['current_run_attempt']}: {report['state']} ({report['mode']})")
    if report["reasons"]:
        summary += ": " + "; ".join(report["reasons"])
    print(" ".join(summary.splitlines()), file=sys.stderr)
    return 0 if not report["reasons"] else 1


if __name__ == "__main__":
    sys.exit(main())
