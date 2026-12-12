#!/usr/bin/env python3
"""Prove storage's topology or lower population at one ci.yaml PR head.

Online: storage_hold_proofs.py <topology|lower> --head <40hex> [--run ID]
        [--evidence NEW_OR_EMPTY_DIR] [--checkout LOCAL_REPOSITORY]
Offline: storage_hold_proofs.py <topology|lower> --offline SAVED_EVIDENCE

Offline results are parser checks, never live CI proof. All inputs remain in the
saved directory. This reader executes no repository code from the requested head.
It uses unchanged writer_hold_proofs and ci_unit_results acquisition/evaluation
helpers, and go_legs.module_entry/places for the saved exact-head placement file.
Python 3 and PyYAML are required. Online acquisition also requires git and gh.

The declarations name TestHeldTopologyRoute, TestHeldLowerRoute and the regression
tests below, including both complementary A-fitting fixtures. Linked writerhold
is 2.15.3, its wrapper 2.15.1. Named native regressions remain native.
Fault-build controls require their own runs, not this green proof.
New evidence uses TMPDIR, with /legion/scratch/tmp as the fallback.
"""

import argparse
from collections import Counter, defaultdict
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from typing import NamedTuple

sys.dont_write_bytecode = True
import writer_hold_proofs as hold  # noqa: E402
import ci_unit_results as ci  # noqa: E402
import go_legs  # noqa: E402

HR = "//packages/envoy/infra/writerhold/heldroute:heldroute_test"
S = "//packages/envoy/infra/streams:streams_test"
W = hold.WRITER
W151 = "//packages/envoy/infra/writerhold:writerhold_buckets_2151_race_test"
C = "//packages/envoy/infra/core:core_test"
R = "//packages/envoy/infra/store:store_test"
MODULE = "github.com/sjawhar/envoy"
NATIVE_STEP = "Unit test envoy Go package"
CONFIG = ".github/go-legs.yaml"
SCRATCH = "/legion/scratch/tmp"
WRITER_UNIT = "envoy-infra-hold/writer-hold"
INFRA_UNIT = "envoy-infra-build/envoy-infra-build"
BAZEL_JOBS = {
    WRITER_UNIT: "envoy-infra-hold / envoy-infra-hold",
    INFRA_UNIT: "envoy-infra-build / envoy-infra-build-share",
}


class RunIdentity(NamedTuple):
    head: str
    run_id: str
    run_attempt: str


def population(parent, children=()):
    """Include each named parent, including intermediate subtest parents."""
    names = {parent}
    for child in children:
        parts = child.split("/")
        names.update(parent + "/" + "/".join(parts[:n]) for n in range(1, len(parts) + 1))
    return tuple(sorted(names))


# Source: heldroute/topology_route_test.go:TestHeldTopologyRoute.
TOPOLOGY_ROUTE = population("TestHeldTopologyRoute", (
    "case_M_make_and_idempotence", "case_R_raise",
    "case_3_lowering_guards/fitting", "case_3_lowering_guards/overfull",
    "case_4_second_hold_refusal", "case_5_aborted_hold_refusal",
    "case_6_operator_released_and_prepare_refusals/released",
    "case_6_operator_released_and_prepare_refusals/prepare",
    "case_7_topology_identity_post_cut/released", "case_7_topology_identity_post_cut/prepare",
    "case_8_held_operator_exact_grant", "case_9_subject_delete_marker_ttl_refusal",
))
# Source: heldroute/lower_route_test.go:TestHeldLowerRoute, including A_fitting's two fixtures.
LOWER_ROUTE = population("TestHeldLowerRoute", (
    "case_1_bytes_A_and_B/A_fitting/agents_finite_consumers_unlimited",
    "case_1_bytes_A_and_B/A_fitting/agents_unlimited_consumers_finite",
    "case_1_bytes_A_and_B/B_overfull_from_finite", "case_1_bytes_A_and_B/B_overfull_from_unlimited",
    "case_1_bytes_A_and_B/B_one_record_short_of_the_reserve",
    "case_2_counts_C_and_D/C_fitting_from_finite", "case_2_counts_C_and_D/C_fitting_from_unlimited",
    "case_2_counts_C_and_D/C_fitting_at_the_limit", "case_2_counts_C_and_D/D_overfull_from_finite",
    "case_2_counts_C_and_D/D_overfull_from_unlimited", "case_3_order_and_mismatch/order",
    "case_3_order_and_mismatch/mismatch", "case_4_age_decrease_refusal/current_age_73h0m0s",
    "case_4_age_decrease_refusal/current_age_0s", "case_5_phase_refusals_and_stamps/released",
    "case_5_phase_refusals_and_stamps/prepare", "case_5_phase_refusals_and_stamps/lowered",
))
# Source: natsgrant/ci_events_test.go:TestNoGrantButTopologyJSReadAndBackupReachesTheCIEventsStream.
GRANT_INVENTORY = population("TestNoGrantButTopologyJSReadAndBackupReachesTheCIEventsStream", (
    "control:_the_Listener_set_given_the_stream's_stored-message_get",
    "control:_Measure_without_its_deny_of_the_stream's_info",
    "control:_the_prepare_operator_given_the_stream's_info",
    "control:_the_prepare_operator_given_the_stream's_update",
    "control:_the_prepare_operator_given_the_stream's_snapshot",
    "control:_the_held_operator_given_the_stream's_direct_get",
    "control:_the_held_operator_acknowledging_the_stream's_snapshot_chunks_on_one_token",
    "control:_the_listener_grant_without_its_CI_publish_deny", "a_wildcard_token_overlaps_CI",
    "a_narrow_CI_allow_still_needs_the_whole-family_deny", "a_concrete_subject_deny_leaves_other_CI_subjects_open",
    "a_single-token_deny_leaves_deeper_CI_subjects_open", "a_CI_deny_covers_the_whole_family",
    "a_broader_wildcard_deny_covers_the_whole_family", "a_disjoint_allow_needs_no_CI_deny",
))
# Source: infra/core/ci_events_users_test.go:TestNoStaticUserOfTheHubReachesTheCIEventsStream.
STATIC_INVENTORY = population("TestNoStaticUserOfTheHubReachesTheCIEventsStream", tuple(
    parent + "/" + child
    for parent in ("no_callout", "beside_a_callout_with_the_streams_operator-made")
    for child in ("control:_the_rendered_listener_user_given_the_stream's_stored-message_get",
                  "control:_the_rendered_listener_user_without_its_CI_publish_deny")
))
# Source: infra/streams/lower_test.go:checkLowerings, checkTwoLowerings and their named callers.
LOWER_CHILDREN = ("fitting", "fits_with_the_reserve", "one_put_short_of_the_reserve", "overfull")
LOWER_STREAMS = (
    population("TestStreamsLowerChecksBytesBeforeUpdating", tuple("max_bytes_" + c for c in
               (*LOWER_CHILDREN, "one_fitting_and_one_overfull")))
    + population("TestStreamsLowerChecksMessageCountBeforeUpdating", tuple("max_msgs_" + c for c in
                 (*LOWER_CHILDREN, "one_fitting_and_one_overfull")))
    + population("TestStreamsLowerTreatsUnlimitedAsAboveEveryFiniteLimit", tuple(
        field + "_" + c for field in ("max_bytes", "max_msgs") for c in LOWER_CHILDREN))
    + ("TestStreamsLowerRefusesAnAgeDecrease",)
)
# Source: infra/writerhold/{streams_lower,barrier,markers}_test.go, the named regressions below.
TOPOLOGY_WRITER = (
    "TestStreamsLowerThenUpdateCompletesOneHold", "TestACompletedStreamsUpdateHoldRefusesLower",
    "TestStreamsLowerAndUpdateUseTheSameTopologyInputs", "TestHoldRefusesAProtectedStoreWithSubjectDeleteMarkers",
)
LOWER_WRITER = (
    "TestStreamsLowerThenUpdateCompletesOneHold", "TestTwoHoldsInARowLeaveOneBarrierRecordOnAThreeCopyBucket",
) + population("TestTheNextHoldsBarrierPutSucceedsOnAJustLoweredBucket", (
    "lowered_with_the_three-record_reserve", "fault_control:_a_one-record_reserve",
))
CHECKS = {
    "topology": {
        "xml": {
            HR: TOPOLOGY_ROUTE,
            S: ("TestStreamsUpdateChangesOnlyReplicas", "TestHeldStreamsUpdateMakesTheTopologyStores",
                "TestStreamsUpdateRefusesUnlimitedToFiniteMaxMsgs", "TestStreamsUpdateRefusesAnAgeDecrease",
                "TestStreamsUpdateRefusesToSetASubjectDeleteMarkerTTL", "TestStreamsLowerRefusesAMarkerEnabledTarget",
                "TestTheCensusKeepsDispatchsRevisionsDurable") + population(
                    "TestStreamsUpdateRefusesUnlimitedToFiniteMaxBytes", ("fitting", "overfull")),
            W: TOPOLOGY_WRITER, C: STATIC_INVENTORY,
            R: population("TestTheHeldOperatorRestoresTheCIStreamWithNoUpdate", (
                "control:_a_new_epoch_on_the_restored_stream",)),
        },
        "wrapper": TOPOLOGY_WRITER,
        "native": {
            "natsgrant": population("TestTheHeldOperatorCoversEveryDeclaredStoreByExactName", (
                "control:_the_reader",)) + population("TestTheHeldStoreBoundaryCoversEveryDeclaredStore", (
                    "control:_held_snapshot_widened_to_every_stream",)) + GRANT_INVENTORY,
            "topology": ("TestEveryDeclaredRowLeavesSubjectDeleteMarkerTTLUnset",),
        },
    },
    "lower": {
        "xml": {HR: LOWER_ROUTE, S: LOWER_STREAMS, W: LOWER_WRITER},
        "wrapper": LOWER_WRITER,
        "native": {
            "topology": ("TestEveryDeclaredBucketKeepsOneRecordPerKey",),
            "internal/holdrecord": population("TestTheOldWorkflowTableRefusesAStreamsLowerIntent", (
                "the_table", "the_client")),
        },
    },
}

reason = hold.reason
guarded = hold.guarded


def write_json(path, value):
    path.write_text(json.dumps(value, sort_keys=True) + "\n")


def placements(evidence, head):
    path = evidence / "go-legs.yaml"
    source = ci.read_json(evidence / "go-legs-source.json")
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    if source != {"head": head, "path": CONFIG, "sha256": digest}:
        raise ci.Refused("go-legs-source.json does not bind the saved YAML bytes to the requested head")
    entry = go_legs.module_entry("packages/envoy", path)
    named, malformed = go_legs.places(entry)
    if malformed:
        raise ci.Refused(f"go_legs.places: malformed placements: {malformed}")
    return named, source


def native_places(named, specification):
    found = {}
    for package in specification["native"]:
        places = [place for place in named if place.package == package]
        if (len(places) != 1 or places[0].job != "envoy-go" or places[0].group is not None
                or not re.fullmatch(r"[1-9][0-9]*", str(places[0].leg))):
            raise ci.Refused(f"{package}: expected one unsplit envoy-go native placement, found "
                             + repr([place.shown() for place in places]))
        found[package] = {"job": f"envoy-go / envoy-go (leg {places[0].leg})", "leg": str(places[0].leg)}
    return found


def unique_job(jobs, name):
    matches = [job for job in jobs if job.get("name") == name]
    if len(matches) != 1:
        raise ci.Refused(f"expected one job {name!r}, found {len(matches)}")
    return matches[0]


def validate_job(job, name, expected):
    for field, value in (("name", name), ("head_sha", expected.head), ("run_id", expected.run_id),
                         ("run_attempt", expected.run_attempt)):
        if str(job.get(field)) != str(value):
            raise ci.Refused(f"{name}: job {field} is {job.get(field)!r}, expected {value!r}")
    hold.positive_id(job["id"])
    hold.check_run_id(job)
    if job.get("status") != "completed" or job.get("conclusion") != "success":
        raise ci.Refused(f"{name}: job is {job.get('status')}/{job.get('conclusion')}, not completed/success")


def artifact_binding(evidence, name, job, expected, report):
    artifacts = ci.read_json(evidence / "artifacts.json")
    matches = [artifact for artifact in artifacts if artifact.get("name") == name]
    if len(matches) != 1:
        raise ci.Refused(f"needed artifact {name!r}: expected one, found {len(matches)}")
    artifact = matches[0]
    hold.positive_id(artifact["id"])
    workflow = artifact.get("workflow_run", {})
    if (artifact.get("expired") is not False or str(workflow.get("id")) != expected.run_id
            or workflow.get("head_sha") != expected.head):
        raise ci.Refused(f"{name}: expired artifact or artifact run/head differs from requested run/head")
    created = hold.timestamp_ns(artifact["created_at"])
    if not hold.timestamp_ns(job["started_at"]) <= created <= hold.timestamp_ns(job["completed_at"]):
        raise ci.Refused(f"{name}: artifact creation is outside exact job/attempt {job['id']}/{expected.run_attempt}")
    binding = {"artifact": artifact, "job_id": job["id"], "job": job["name"],
               "check_run_id": hold.check_run_id(job), "run_attempt": job["run_attempt"]}
    report["bindings"][name] = binding
    if not (evidence / name).is_dir():
        raise ci.Refused(f"{name}: missing downloaded artifact directory")
    return evidence / name


def record_population(report, kind, owner, names, observed, **binding):
    found = {name: {action: observed[name][action] for action in ("pass", "fail", "skip")}
             for name in names}
    missing = [name for name, counts in found.items() if counts != {"pass": 1, "fail": 0, "skip": 0}]
    report["populations"].append({"kind": kind, "owner": owner, "required": list(names),
                                  "found": found, "missing": missing, **binding})
    for name in missing:
        reason(report, f"{owner}: required {kind} row {name}: expected one pass and no fail/skip, found {found[name]}")


def wrapper_rows(path, report):
    """Bind verbose inner Go terminals to their own package's final `ok` line.

    run_2151_race.sh runs whole Go packages with -race -count=1 -v. Its
    sh_test XML is only a wrapper receipt, not an individual Go test report.
    """
    rows, pending, packages = defaultdict(Counter), [], Counter()
    for line in path.read_text().splitlines():
        terminal = re.match(r"^\s*--- (PASS|FAIL|SKIP): (\S+) \(", line)
        if terminal:
            pending.append((terminal[2], terminal[1].lower()))
            if terminal[1] != "PASS":
                reason(report, f"{path}: inner Go test {terminal[2]} ended {terminal[1]}")
        package = re.match(r"^(ok|FAIL)\s+(github\.com/\S+)(?:\s|$)", line)
        if package:
            packages[package[2]] += 1
            if package[1] != "ok" or "(cached)" in line:
                reason(report, f"{path}: inner package did not execute successfully: {line}")
            if package[2] == hold.WRITER_PACKAGE:
                for name, action in pending:
                    rows[name][action] += 1
            pending = []
    if pending or packages[hold.WRITER_PACKAGE] != 1:
        reason(report, f"{path}: expected one terminal writerhold package block and no unbound test terminals")
    return rows


def wrapper_shards(entries, report):
    groups = defaultdict(list)
    for identity, _ in entries:
        groups[(ci.json_key(identity.get("configuration")), identity.get("run"), identity.get("attempt"))].append(identity.get("shard"))
    if len(groups) != 1:
        reason(report, f"{W151}: expected one configuration/run/attempt, found {len(groups)}")
    for (_, run, attempt), shards in groups.items():
        if type(run) is not int or run != 1 or type(attempt) is not int or attempt != 1 or Counter(shards) != Counter(range(1, 5)):
            reason(report, f"{W151}: expected run 1 attempt 1 shards [1, 2, 3, 4], found {run}/{attempt}/{shards}")


def judge_bazel(evidence, specification, producers, changes, expected, report):
    xml = specification["xml"]
    units = {WRITER_UNIT: (HR, W, W151), INFRA_UNIT: tuple(label for label in xml if label not in (HR, W))}
    observed = defaultdict(lambda: defaultdict(Counter))
    wrapper = defaultdict(Counter)
    helper_spec = {"xml": xml, "logs": {}, "exact_xml": {}}
    helper_observed = {kind: defaultdict(lambda: defaultdict(Counter)) for kind in ("xml", "logs")}
    used_reports = set()
    plan_identity = expected._replace(run_attempt=hold.positive_id(changes["run_attempt"]))
    plan_bound = guarded(report, "configured-plan binding", artifact_binding,
                         evidence, "configured-plan", changes, plan_identity, report)
    for unit, required in units.items():
        selected = guarded(report, unit + " configured plan", ci.selected_plan, unit,
                           evidence / "configured-plan/configured-plan.json",
                           expected.head, expected.run_id, expected.run_attempt) if plan_bound else None
        plan = {}
        unit_report = {"required_targets": list(required), "planned_legs": [], "legs": {}}
        report["units"][unit] = unit_report
        if selected is not None:
            plan, state, reasons, profile, plan_attempt, plan_sha256 = selected
            unit_report.update(plan_state=state, profile=profile, plan_run_attempt=plan_attempt,
                               plan_sha256=plan_sha256, planned_legs=sorted(plan))
            for message in reasons:
                reason(report, message)
            if plan_attempt != plan_identity.run_attempt:
                reason(report, f"{unit}: configured plan run_attempt {plan_attempt} differs from "
                               f"changes job run_attempt {plan_identity.run_attempt}")
            if state != "planned":
                reason(report, f"{unit}: required configured group was not planned")
        missing = guarded(report, f"{unit} plan coverage", ci.required_missing, plan, required)
        if missing:
            reason(report, f"{unit}: required target absent from selected plan: {', '.join(sorted(missing))}")
        seen = set()
        producer = producers[unit]
        for leg, planned in sorted(plan.items()):
            name = ci.artifact_prefix(unit) + "-" + leg
            if producer is None:
                continue
            folder = guarded(report, name, artifact_binding, evidence, name, producer, expected, report)
            if folder is None:
                continue
            evaluated = guarded(report, name, ci.evaluate_leg, folder, planned,
                                expected.head, expected.run_id, plan_attempt,
                                expected.run_attempt, plan_sha256)
            if evaluated is None:
                continue
            rows, events, results, invocation = evaluated
            if invocation["run_attempt"] != str(producer["run_attempt"]):
                reason(report, f"{name}: invocation run_attempt {invocation['run_attempt']} differs from "
                               f"producing job run_attempt {producer['run_attempt']}")
            policy = hold.judge_leg_policy(events, results, required, report)
            unit_report["legs"][str(leg)] = {"artifact": name, "invocation": invocation,
                "job_id": producer["id"], "targets": sorted(results), "results": rows, "policy": policy}
            if seen & set(results):
                reason(report, f"{unit}: targets repeat across selected legs: {sorted(seen & set(results))}")
            seen.update(results)
            for label, entries in results.items():
                if label == W151:
                    wrapper_shards(entries, report)
                for identity, payload in entries:
                    if label not in required:
                        continue
                    if ci.execution(payload) != "executed":
                        reason(report, f"{hold.result_source(label, identity)}: {ci.execution(payload)}, not executed")
                    configuration = identity.get("configuration", {}).get("id")
                    if (not isinstance(configuration, str) or not configuration
                            or type(identity.get("shard")) is not int or identity["shard"] < 0
                            or type(identity.get("run")) is not int or identity["run"] != 1
                            or type(identity.get("attempt")) is not int or identity["attempt"] != 1):
                        reason(report, f"{label}: incomplete or unexpected full BEP result identity: {identity}")
                    # Bind each required report to its own target and full result identity.
                    valid = True
                    for kind in ("test.xml", "test.log"):
                        path = guarded(report, label, ci.report_path, folder, payload, kind, "Bazel", kind)
                        if path is None:
                            valid = False
                            continue
                        prefix = Path("testlogs") / label[2:].replace(":", "/")
                        if not path.relative_to(folder).is_relative_to(prefix) or path.resolve() in used_reports:
                            reason(report, f"{label}: {kind} is not a distinct report of this target/result: {path}")
                            valid = False
                        used_reports.add(path.resolve())
                    if not valid:
                        continue
                    hold.read_reports(folder, label, identity, payload, helper_spec, helper_observed, report)
                    if label == W151:
                        path = ci.report_path(folder, payload, "test.log", "Bazel", "test.log")
                        parsed = guarded(report, str(path), wrapper_rows, path, report)
                        for name, counts in (parsed or {}).items():
                            wrapper[name].update(counts)
            # XML parsing and skip/failure checks use the existing reader, once per result.
        unit_report["found_targets"] = sorted(seen)
        for label in set(required) - seen:
            reason(report, f"{unit}: required target missing from evaluated targets: {label}")
    for label, names in xml.items():
        for name, counts in helper_observed["xml"][label].items():
            observed[label][name].update({"pass": counts["passed"], "fail": counts["failed"]})
        record_population(report, "bazel-xml", label, names, observed[label],
                          profile="external-2.15.3" if label == HR else "linked-2.15.3-race")
    record_population(report, "wrapper-inner-log", W151, specification["wrapper"], wrapper,
                      package=hold.WRITER_PACKAGE, profile="2.15.1-race")


def judge_native(evidence, specification, locations, jobs, expected, report):
    by_job = defaultdict(list)
    for package, location in locations.items():
        by_job[location["job"]].append(package)
    for name, packages in by_job.items():
        def read_job():
            job = unique_job(jobs, name)
            validate_job(job, name, expected)
            report["native_jobs"][name] = job
            return job
        job = guarded(report, name, read_job)
        observed = defaultdict(lambda: defaultdict(Counter))
        files = []
        if job is not None:
            artifact = f"go-test-events-{hold.check_run_id(job)}"
            folder = guarded(report, artifact, artifact_binding, evidence, artifact, job, expected, report)
            steps = [step for step in job.get("steps", []) if step.get("name") == NATIVE_STEP]
            if len(steps) != 1 or steps[0].get("conclusion") != "success" or steps[0].get("status") != "completed":
                reason(report, f"{name}: expected one completed successful {NATIVE_STEP!r} step")
            elif folder is not None:
                def read_events():
                    start = hold.timestamp_ns(steps[0]["started_at"])
                    end = hold.timestamp_ns(steps[0]["completed_at"])
                    if start > end:
                        raise ci.Refused("native step ends before it starts")
                    required_packages = {MODULE + "/" + package for package in packages}
                    paths = sorted(folder.glob("database-skips-*.jsonl"))
                    if not paths:
                        raise ci.Refused(f"{artifact}: missing native database-skips Go event file")
                    for path in paths:
                        events = [json.loads(line) for line in path.read_text().splitlines() if line.strip()]
                        if not events:
                            raise ci.Refused(f"{path}: empty native events file")
                        files.append({"file": str(path.relative_to(evidence)), "events": len(events)})
                        for event in events:
                            if not event.get("Package") or not isinstance(event.get("Action"), str):
                                raise ci.Refused(f"{path}: event has no Package or Action")
                            when = hold.timestamp_ns(event["Time"])
                            # Actions step timestamps have one-second resolution.
                            if not start - 1_000_000_000 <= when <= end + 1_000_000_000:
                                raise ci.Refused(f"{path}: event is outside {NATIVE_STEP!r}, not this native profile")
                            package = event["Package"]
                            action = event["Action"]
                            test = event.get("Test", "")
                            observed[package][test][action] += 1
                            if package in required_packages and test and action in ("fail", "skip"):
                                reason(report, f"{name}: {package}/{test} has a {action} event")
                            if (package in required_packages and action == "output" and not test
                                    and re.fullmatch(r"ok[ \t]+" + re.escape(package)
                                                     + r"[ \t]+\(cached\)(?:[ \t]+[^\r\n]*)?\r?\n?",
                                                     event.get("Output", ""))):
                                raise ci.Refused(f"{path}: cached native package summary is not execution evidence")
                guarded(report, name + " Go events", read_events)
        for package in packages:
            full = MODULE + "/" + package
            record_population(report, "native-go-events", full,
                              ("",) + specification["native"][package], observed[full],
                              job=name, leg=locations[package]["leg"],
                              job_id=job.get("id") if job else None, files=files, profile="untagged-native")


def judge(evidence, check, report):
    request = ci.read_json(evidence / "request.json")
    if request.get("check") != check or request.get("repository") != hold.REPOSITORY:
        raise ci.Refused("request.json: requested check or repository differs")
    head = request["head"]
    if not isinstance(head, str) or not re.fullmatch(r"[0-9a-f]{40}", head):
        raise ci.Refused("request.json: head must contain 40 lowercase hexadecimal digits")
    run = ci.read_json(evidence / "run.json")
    jobs = ci.read_json(evidence / "jobs.json")
    if (run.get("head_sha") != head or str(run.get("id")) != hold.positive_id(request["run_id"])
            or run.get("path") != hold.WORKFLOW or run.get("event") != "pull_request"):
        raise ci.Refused("run.json: wrong requested head/run or not a ci.yaml pull_request run")
    expected = RunIdentity(head, str(run["id"]), hold.positive_id(run["run_attempt"]))
    report.update(head=head, run_id=run["id"], run_attempt=run["run_attempt"])
    producers = {}
    for unit, name in BAZEL_JOBS.items():
        def read_job():
            job = unique_job(jobs, name)
            validate_job(job, name, expected)
            report["bazel_jobs"][unit] = job
            return job
        producers[unit] = guarded(report, name, read_job)
    changes = unique_job(jobs, "changes")
    validate_job(changes, "changes", expected._replace(run_attempt=hold.positive_id(changes["run_attempt"])))
    named, source = placements(evidence, head)
    report["go_legs_source"] = source
    locations = native_places(named, CHECKS[check])
    report["native_placements"] = locations
    guarded(report, "Bazel evidence", judge_bazel, evidence, CHECKS[check], producers, changes, expected, report)
    guarded(report, "native evidence", judge_native, evidence, CHECKS[check], locations, jobs, expected, report)


def online(args, evidence, report):
    # Fetch no repository file through GitHub. The caller fetches the requested head by name.
    command = ["git", "-C", str(args.checkout), "show", f"{args.head}:{CONFIG}"]
    completed = subprocess.run(command, capture_output=True, check=False)
    if completed.returncode:
        raise ci.Refused(f"requested head's {CONFIG} blob unavailable in --checkout: "
                         + completed.stderr.decode(errors="replace").strip())
    (evidence / "go-legs.yaml").write_bytes(completed.stdout)
    write_json(evidence / "go-legs-source.json", {"head": args.head, "path": CONFIG,
               "sha256": hashlib.sha256(completed.stdout).hexdigest()})
    named, _ = placements(evidence, args.head)
    locations = native_places(named, CHECKS[args.check])
    runs = hold.api_list(f"actions/workflows/ci.yaml/runs?head_sha={args.head}&event=pull_request&per_page=100", "workflow_runs")
    runs = [run for run in runs if run.get("head_sha") == args.head and run.get("path") == hold.WORKFLOW
            and run.get("event") == "pull_request" and (not args.run or str(run["id"]) == args.run)]
    if not runs:
        raise ci.Refused(f"no ci.yaml pull_request run for requested head {args.head} and run {args.run}")
    run = max(runs, key=lambda item: int(item["id"]))
    write_json(evidence / "run.json", run)
    write_json(evidence / "request.json", {"repository": hold.REPOSITORY, "check": args.check,
               "head": args.head, "run_id": str(run["id"])})
    report["run_id"] = run["id"]
    jobs = hold.api_list(f"actions/runs/{run['id']}/jobs?filter=latest&per_page=100", "jobs")
    write_json(evidence / "jobs.json", jobs)
    expected = RunIdentity(args.head, str(run["id"]), hold.positive_id(run["run_attempt"]))
    report["run_attempt"] = run["run_attempt"]
    artifacts = hold.api_list(f"actions/runs/{run['id']}/artifacts?per_page=100", "artifacts")
    write_json(evidence / "artifacts.json", artifacts)
    def download(name, job, identity=expected):
        validate_job(job, job["name"], identity)
        # Validate metadata before download, without requiring a directory yet.
        matches = [artifact for artifact in artifacts if artifact.get("name") == name]
        if len(matches) != 1 or matches[0].get("expired") is not False:
            raise ci.Refused(f"needed artifact {name!r}: absent, repeated or expired")
        hold.gh("run", "download", str(run["id"]), "-R", hold.REPOSITORY, "-n", name, "-D", str(evidence / name))
        artifact_binding(evidence, name, job, identity, report)
    changes = guarded(report, "changes", unique_job, jobs, "changes")
    if changes:
        plan_identity = expected._replace(run_attempt=hold.positive_id(changes["run_attempt"]))
        guarded(report, "download configured-plan", download, "configured-plan", changes, plan_identity)
    for unit, name in BAZEL_JOBS.items():
        producer = guarded(report, name, unique_job, jobs, name)
        selected = guarded(report, unit + " configured plan", ci.selected_plan, unit,
                           evidence / "configured-plan/configured-plan.json",
                           expected.head, expected.run_id, expected.run_attempt)
        if producer is not None and selected is not None:
            for leg in selected[0]:
                artifact = ci.artifact_prefix(unit) + "-" + leg
                guarded(report, "download " + artifact, download, artifact, producer)
    for name in sorted({location["job"] for location in locations.values()}):
        job = guarded(report, name, unique_job, jobs, name)
        if job:
            artifact = guarded(report, name + " check run", hold.check_run_id, job)
            if artifact:
                guarded(report, "download native " + name, download, "go-test-events-" + artifact, job)
    judge(evidence, args.check, report)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("check", choices=CHECKS)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--head", help="40 lowercase hexadecimal digits of the requested PR head")
    mode.add_argument("--offline", type=Path, help="parse saved evidence without git, GitHub, or a CI proof claim")
    parser.add_argument("--run", help="select this ci.yaml PR run instead of the newest matching run")
    parser.add_argument("--evidence", type=Path, help="preserve downloads in this new or empty directory")
    parser.add_argument("--checkout", type=Path, default=Path.cwd(), help="local repository containing the requested head (default: current directory)")
    args = parser.parse_args()
    if args.offline and (args.run or args.evidence or args.checkout != Path.cwd()):
        parser.error("--offline cannot be combined with --run, --evidence, or --checkout")
    if args.head and not re.fullmatch(r"[0-9a-f]{40}", args.head):
        parser.error("--head must contain 40 lowercase hexadecimal digits")
    if args.run:
        try:
            hold.positive_id(args.run)
        except ValueError as error:
            parser.error(str(error))
    report = {"schema": 1, "check": "storage-v-held-" + args.check, "head": args.head,
              "run_id": args.run, "run_attempt": None, "bazel_jobs": {},
              "evidence_kind": "offline-parser-check" if args.offline else "live-ci-record",
              "ci_proof": False, "state": "refused", "reasons": [], "units": {},
              "bindings": {}, "populations": [], "native_placements": {}, "native_jobs": {},
              "go_legs_source": None, "requirements": CHECKS[args.check]}
    evidence = None
    try:
        if args.offline:
            evidence = args.offline.resolve()
            report["evidence_dir"] = str(evidence)
            judge(evidence, args.check, report)
        else:
            evidence = args.evidence or Path(tempfile.mkdtemp(
                prefix="storage-hold-proofs-", dir=os.environ.get("TMPDIR") or SCRATCH))
            evidence = evidence.resolve()
            report["evidence_dir"] = str(evidence)
            if evidence.exists() and (not evidence.is_dir() or any(evidence.iterdir())):
                parser.error(f"--evidence must be a new or empty directory: {evidence}")
            evidence.mkdir(parents=True, exist_ok=True)
            online(args, evidence, report)
    except Exception as error:
        reason(report, f"{type(error).__name__}: {error}")
    if not report["reasons"]:
        report["state"] = "proven"
        report["ci_proof"] = not bool(args.offline)
    if evidence is not None and not args.offline and evidence.is_dir():
        try:
            write_json(evidence / "verdict.json", report)
        except OSError as error:
            reason(report, f"cannot preserve verdict.json: {error}")
            report.update(state="refused", ci_proof=False)
    print(json.dumps(report, sort_keys=True))
    return 0 if report["state"] == "proven" else 1


if __name__ == "__main__":
    sys.exit(main())
