#!/usr/bin/env python3
"""Retain and qualify the full first-parent storestate consumer proof."""

import argparse
import hashlib
import importlib.util
import json
import math
import os
import runpy
from pathlib import Path, PurePosixPath
import shutil
import subprocess
import sys
import tarfile
from urllib.parse import unquote, urlsplit
import zipfile

SOURCE = "3bfbc37671650c51affd9c0c83ebe909390fa5de"
TREE = "7641390c05330ef160441908755418797ad90ecf"
BASE = "6a0183455203069d558b678318b6fc2754664e59"
BRANCH = "scratch/i7439-storestate-proof-57-3bfb"
WORKFLOW = ".github/workflows/i7439-storestate-proof.yaml"
HELPER = ".github/scripts/i7439-storestate-proof.py"
CONSUMERS = {
    "//packages/envoy/cmd/dispatch:event_store_boot_test": ("small", "short", 60, None, "server_before_starting_state", {"TestDispatchAppliesTheEventStoreAtBoot": 60}),
    "//packages/envoy/cmd/dispatch:event_store_late_repository_test": ("small", "short", 60, None, "server_migrated", {"TestLegionReaderReadsNoRowOfARepositoryAPrivateProjectNamesAfterBoot": 60}),
    "//packages/envoy/cmd/dispatch:event_store_reader_filter_test": ("small", "short", 60, None, "server_migrated", {"TestLegionReaderReadsNoGitHubOrCIRowOfAPrivateProjectsRepository": 60}),
    "//packages/envoy/cmd/event-jobs:event_jobs_code_survival_containers_test": ("medium", "moderate", 120, 1500, "server_migrated", {"TestCodeSurvivalLive": 120}),
    "//packages/envoy/cmd/event-jobs:event_jobs_git_facts_containers_test": ("medium", "moderate", 120, 1500, "server_migrated", {"TestGitFactsLive": 120}),
    "//packages/envoy/cmd/listener:event_store_containers_test_part_1": ("small", "short", 60, 5000, "server_migrated", {"TestOneRecordThroughTheListenerPart1": 60}),
    "//packages/envoy/cmd/listener:event_store_containers_test_part_2": ("small", "short", 60, 5000, "server_migrated", {"TestOneRecordThroughTheListenerPart2": 60}),
    "//packages/envoy/cmd/listener:event_store_containers_test_part_3": ("small", "short", 60, 5000, "server_migrated", {"TestOneRecordThroughTheListenerPart3": 60}),
    "//packages/envoy/cmd/listener:event_store_containers_test_part_4": ("small", "short", 60, 5000, "server_migrated", {"TestOneRecordThroughTheListenerPart4": 60}),
    "//packages/envoy/cmd/listener:event_store_containers_test_part_5": ("small", "short", 60, 5000, "server_migrated", {"TestOneRecordThroughTheListenerPart5": 60}),
    "//packages/envoy/cmd/listener:event_store_containers_test_part_6": ("small", "short", 60, 5000, "server_migrated", {"TestOneRecordThroughTheListenerPart6": 60}),
    "//packages/envoy/cmd/listener:event_store_containers_test_part_7": ("small", "short", 60, 5000, "server_migrated", {"TestOneRecordThroughTheListenerPart7": 60}),
    "//packages/envoy/cmd/listener:event_store_containers_test_part_8": ("small", "short", 60, 5000, "server_migrated", {"TestOneRecordThroughTheListenerPart8": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_11_test": ("medium", "moderate", 300, 1500, "server_migrated", {"TestIssueCIWaits": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_13_test": ("medium", "moderate", 300, 1500, "server_migrated", {"TestAHeadlessCIMarkerMarksTheIssuesOfItsJobOrRun": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_14_test": ("medium", "moderate", 300, 1500, "server_migrated", {"TestStageVisitSegmentsReadManyJobsUnderTheReaderLimits": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_8_test": ("medium", "moderate", 300, 2500, "server_volume_timeline", {"TestTimelineHistoryAndCredits": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_9_test": ("medium", "moderate", 300, 2500, "server_volume_migrated", {"TestTelemetryVisibilityAndDeliveryReads": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_blocked_by_edges_test": ("small", "short", 60, 1500, "server_migrated", {"TestTheStoredBlockedByEdgesEqualTheLiveView": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_blocker_waits_test": ("small", "short", 60, 1500, "server_migrated", {"TestTheStoredBlockerWaitsEqualTheLiveViews": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_check_attempts_test": ("medium", "moderate", 300, 2500, "server_volume_migrated", {"TestEveryCheckRunHasItsStageRecord": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_check_attempts_timeline_test": ("small", "short", 60, 2500, "server_volume_migrated", {"TestTimelineCheckAttempts": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_check_private_project_test": ("small", "short", 60, 2500, "server_volume_migrated", {"TestAPrivateCheckProjectLeavesNoNextCheckInAPublicVisit": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_check_private_result_test": ("small", "short", 60, 2500, "server_volume_migrated", {"TestAPrivateChecksResultReachesNoPublicVisit": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_check_result_before_attempts_test": ("small", "short", 60, 2500, "server_volume_before_check_attempts", {"TestAResultStoredBeforeCheckAttemptsReachesNoPublicView": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_check_runs_fill_test": ("small", "short", 60, 2500, "server_volume_migrated", {"TestCheckRunsKeepTheirStageRecordsThroughTheOneTimeFill": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_ci_marker_test": ("medium", "moderate", 300, 1500, "server_migrated", {"TestIssueCIWaitTreatsLaterMarkerAsUnknown": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_ci_stale_open_test": ("small", "short", 60, 1500, "server_migrated", {"TestIssueCIWaitMarksStaleOpenUnknown": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_ci_unknown_attempt_test": ("small", "short", 60, 1500, "server_migrated", {"TestIssueCIWaitUnknownAttemptDoesNotInventJoblessTime": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_ci_wait_volume_test": ("medium", "moderate", 120, 1500, "server_volume_ci_wait_volume", {"TestIssueCIWaitReadsWithinReaderLimitsAtVolume": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_claim_intervals_edge_test": ("small", "short", 60, 1500, "server_migrated", {"TestIssueIntervalsMatchTheFormerViewOnEDGE": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_claim_intervals_mix_test": ("small", "short", 60, 1500, "server_migrated", {"TestIssueIntervalsMatchTheFormerViewOnMIX": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_claim_intervals_tl_test": ("small", "short", 60, 1500, "server_migrated", {"TestIssueIntervalsMatchTheFormerViewOnTL": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_claim_intervals_wide_test": ("small", "short", 60, 1500, "server_migrated", {"TestIssueIntervalsMatchTheFormerViewOnWIDE": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_claim_views_memory_test": ("small", "short", 60, 1500, "server_migrated", {"TestTheRefreshStoresIssuesOfManyClaimStatesAndWaitsUnder256MiB": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_claim_visits_edge_test": ("small", "short", 60, 1500, "server_migrated", {"TestStageVisitsMatchTheFormerViewOnEDGE": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_claim_visits_mix_test": ("small", "short", 60, 1500, "server_migrated", {"TestStageVisitsMatchTheFormerViewOnMIX": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_claim_visits_tl_test": ("small", "short", 60, 1500, "server_migrated", {"TestStageVisitsMatchTheFormerViewOnTL": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_claim_visits_wide_test": ("small", "short", 60, 1500, "server_migrated", {"TestStageVisitsMatchTheFormerViewOnWIDE": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_document_versions_test": ("small", "short", 60, 1500, "server_migrated", {"TestTheDocumentVersionsOfAnIssueReadInLinearMemory": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_github_use_volume_test": ("medium", "moderate", 300, 2500, "server_volume_github_use", {"TestGithubUseViewsReadThirtyDaysUnderTheReaderLimits": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_issue_lives_starting_state_migration_test": ("small", "short", 60, 1500, "server_before_starting_state", {"TestTheMigrationStoresAgainTheTimelinesOfDoneStartingStates": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_issue_lives_starting_state_test": ("small", "short", 60, 1500, "server_migrated", {"TestAStatusFirstSeenOnALaterWriteIsNoMove": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_linear_views_test": ("medium", "moderate", 300, 1500, "server_migrated", {"TestTheLinearViewsGiveTheQuadraticViewsRows": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_prerequisite_edges_test": ("medium", "moderate", 120, 1500, "server_migrated", {"TestPrerequisiteEdges": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_private_credit_refresh_test": ("small", "short", 60, 1500, "server_migrated", {"TestPublicSegmentsHideAPrivateCreditWhicheverRefreshRunsFirst": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_spec_lock_segments_test": ("small", "short", 60, 1500, "server_migrated", {"TestStageVisitSegmentsSpecLockFollowsTheDesignGateChanges": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_timeline_figures_test": ("medium", "moderate", 300, 1500, "server_migrated", {"TestTheTimelinesFiguresByIssueType": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_timeline_unknown_test": ("medium", "moderate", 300, 1500, "server_migrated", {"TestTheTimelineReadsTheHistoryLoadsUnknownIntervals": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_timeline_volume_test": ("large", "long", 840, 2500, "server_volume_migrated", {"TestTheTimelineReadsOneIssueInUnderASecond": 840, "TestTimelineRefreshKeepsFullBatchMemoryBounded": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_tree_facts_cache_test": ("small", "short", 60, 1500, "server_migrated", {"TestTheStoredTreeFactsReadRightWithTheQueryConditionCacheOn": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_tree_facts_test": ("medium", "moderate", 300, 1500, "server_migrated", {"TestTheStoredTreeFactsEqualTheLiveViews": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_unknown_interval_test": ("small", "short", 60, 1500, "server_migrated", {"TestAnUnknownIntervalChangesOnlyTheTimeItCovers": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_unknown_migration_test": ("small", "short", 60, 1500, "server_before_unknown_intervals", {"TestTheMigrationMarksTheIssuesOfTheUnknownRowsStoredBeforeIt": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_unknown_stage_visit_test": ("small", "short", 60, 1500, "server_migrated", {"TestAStageVisitAcrossAnIntervalReadsUnknownForTheTimeItCoversAlone": 60}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_versions_blockers_test": ("medium", "moderate", 300, 1500, "server_migrated", {"TestLegionReaderReadsTheVersionsPromptsAndWaitsOfAPublicProjectAlone": 300, "TestTheHoursIssuesWaitedOnABlocker": 300, "TestThePromptsCountDeliveriesNotSends": 300, "TestTheReleaseAResumedSessionLoaded": 300, "TestTheSpecAndPlanVersionsOfAnIssue": 300}),
    "//packages/envoy/internal/dispatch/telemetry:telemetry_containers_window_views_test": ("small", "short", 60, 1500, "server_migrated", {"TestTheWindowViewsReadTheFieldsTheyCountAlone": 60}),
}
CASE_CAPS = {target: profile[-1] for target, profile in CONSUMERS.items()}
CASES = {target: list(caps) for target, caps in CASE_CAPS.items()}
DECLARATIONS = {}
for target, (size, timeout, deadline, memory, service, caps) in CONSUMERS.items():
    name = target.split(":", 1)[1]
    inner = "event_store_containers_test_part_1" if target.startswith("//packages/envoy/cmd/listener:") else name
    services = ["//bazel/clickhouse:" + service, "//bazel/nats:server_event_store"]
    if target.startswith("//packages/envoy/cmd/dispatch:"):
        services.append("//bazel/postgres:server")
    DECLARATIONS[target] = {
        "tags": ["block-network", f"deadline:{deadline}", "go-case-cap"]
                + ([f"resources:memory:{memory}"] if memory is not None else []),
        "args": [str(deadline), f"$(rootpath :{name}_service)", f"$(rootpath :{inner}_inner)",
                 "-test.paniconexit0", "-test.run", "^(" + "|".join(caps) + ")$$"],
        "services": services, "deadline_seconds": [deadline],
        "target_compatible_with": [], "exec_compatible_with": [], "timeout": timeout, "size": size,
        "runner_requirements": ["linux-sandbox", "linux-sandbox-network-isolation"]
                               + ["test-owned-service:" + value for value in services],
    }
FIXTURES = {
    "//bazel/clickhouse:" + name for name in (
        "state_before_check_attempts", "state_before_starting_state", "state_before_unknown_intervals",
        "state_ci_wait_volume", "state_github_use_volume", "state_migrated",
    )
}
SERVICES = {
    "//bazel/clickhouse:" + name for name in (
        "server_before_starting_state", "server_before_unknown_intervals", "server_migrated",
        "server_volume_before_check_attempts", "server_volume_ci_wait_volume", "server_volume_github_use",
        "server_volume_migrated", "server_volume_timeline",
    )
}
PREBUILD = [*CASES, *sorted(FIXTURES | SERVICES)]
STATE_RESOURCES = {"cpu": 2, "memory": 1500}
MINIMUM_MEMORY_MB = max(profile[3] or 0 for profile in CONSUMERS.values())
MECHANISMS = (
    ".bazelrc", ".bazelversion", "MODULE.bazel", "MODULE.bazel.lock", ".github/ci-tools.yaml",
    ".github/actions/setup-bazel", ".github/scripts/ci-tools.sh",
    ".github/scripts/ci-build-and-test.sh", ".github/scripts/ci-failed-targets.py",
    ".github/scripts/ci-oom-kills.sh", ".github/workflows/ci.yaml",
    "bazel/go", "bazel/sh", "bazel/tools", "bazel/clickhouse", "bazel/nats", "bazel/postgres", "bazel/casecap",
    "bazel/redpanda", "bazel/test-case-exceptions.tsv", "patches/rules_go-case-cap.patch", "bazel/patches",
    "bazel/change_base.bzl", "bazel/stage-change-base.py", "bazel/change-base.sh", "bazel/change-base-archive.sh",
    "packages/envoy/cmd/dispatch", "packages/envoy/cmd/event-jobs", "packages/envoy/cmd/listener",
    "packages/envoy/internal/dispatch/telemetry", "packages/envoy/internal/testwait",
)


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def save(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n", encoding="utf-8")


def load(path):
    return json.loads(path.read_text(encoding="utf-8"))


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def label(value):
    return value[2:] if value.startswith("@@//") else value


def git(workspace, *arguments):
    return subprocess.check_output(["git", *arguments], cwd=workspace)


def guard(root, workspace, name):
    observed = {}
    for key, arguments in (
        ("head", ("rev-parse", "HEAD")),
        ("tree", ("rev-parse", "HEAD^{tree}")),
        ("status", ("status", "--porcelain=v1", "--untracked-files=all")),
        ("patch", ("diff", "--binary", "HEAD")),
    ):
        result = subprocess.run(["git", *arguments], cwd=workspace, capture_output=True, check=False)
        (root / f"source-{name}.{key}").write_bytes(result.stdout)
        (root / f"source-{name}.{key}.stderr").write_bytes(result.stderr)
        observed[key] = {"exit": result.returncode, "sha256": digest(root / f"source-{name}.{key}")}
    valid = all(row["exit"] == 0 for row in observed.values())
    valid = valid and (root / f"source-{name}.head").read_text().strip() == SOURCE
    valid = valid and (root / f"source-{name}.tree").read_text().strip() == TREE
    valid = valid and not (root / f"source-{name}.status").read_bytes()
    valid = valid and not (root / f"source-{name}.patch").read_bytes()
    save(root / f"source-{name}.json", {"observed": observed, "clean_expected_source": valid})
    require(valid, f"Source identity or working files changed at {name}")


def source(root, workspace):
    root.mkdir(parents=True, exist_ok=True)
    for path, name in ((WORKFLOW, "recipe.yaml"), (HELPER, "proof.py")):
        shutil.copyfile(workspace / path, root / name)
    head = git(workspace, "rev-parse", "HEAD").decode().strip()
    parents = git(workspace, "show", "-s", "--format=%P", head).decode().split()
    head_tree = git(workspace, "rev-parse", head + "^{tree}").decode().strip()
    event = load(root / "push-event.json")
    identity = {
        "workflow_head": head, "workflow_tree": head_tree, "workflow_parents": parents,
        "source_sha": parents[0] if parents else None,
        "source_tree": git(workspace, "rev-parse", head + "^1^{tree}").decode().strip() if parents else None,
        "comparison_base": BASE,
    }
    save(root / "source-identity.json", identity)
    (root / "workflow-head.commit").write_bytes(git(workspace, "cat-file", "commit", head))
    (root / "head-status.txt").write_bytes(git(workspace, "status", "--porcelain=v1", "--untracked-files=all"))
    require(os.environ["GITHUB_EVENT_NAME"] == "push", "Only push events qualify")
    require(os.environ["GITHUB_RUN_ATTEMPT"] == "1", "A rerun of the hosted workflow does not qualify")
    require(os.environ["GITHUB_REF"] == event.get("ref") == "refs/heads/" + BRANCH,
            "The event does not name the isolated scratch branch")
    require(head == os.environ["GITHUB_SHA"] == os.environ["GITHUB_WORKFLOW_SHA"] == event.get("after")
            == event.get("head_commit", {}).get("id"), "Event, workflow and checkout heads differ")
    require(event.get("head_commit", {}).get("tree_id") == head_tree,
            "The push event tree differs from the checked workflow tree")
    require(event.get("repository", {}).get("full_name") == os.environ["GITHUB_REPOSITORY"],
            "The push event names another repository")
    require(os.environ["GITHUB_WORKFLOW_REF"] == os.environ["GITHUB_REPOSITORY"] + "/" + WORKFLOW + "@refs/heads/" + BRANCH,
            "The workflow reference is not the installed recipe on the scratch branch")
    require(parents == [SOURCE] and identity["source_tree"] == TREE,
            "The workflow must have exactly the pinned candidate as its sole parent")
    require(not (root / "head-status.txt").read_bytes(), "The workflow checkout is not clean")
    changes = git(workspace, "diff", "--name-status", "--no-renames", SOURCE, head).decode().splitlines()
    require(sorted(changes) == sorted(["A\t" + WORKFLOW, "A\t" + HELPER]),
            "The child must add only the two recipe paths")
    recipes = []
    for path, name in ((WORKFLOW, "recipe.yaml"), (HELPER, "proof.py")):
        entry = git(workspace, "ls-tree", head, "--", path).decode().strip()
        require(entry.startswith("100644 blob "), f"The recipe is not a regular 100644 blob: {path}")
        require(git(workspace, "show", head + ":" + path) == (root / name).read_bytes(),
                f"The retained recipe differs from the workflow commit: {path}")
        recipes.append({"path": path, "tree_entry": entry, "sha256": digest(root / name), "retained": name})
    save(root / "recipe-identities.json", recipes)
    (root / "source.commit").write_bytes(git(workspace, "cat-file", "commit", SOURCE))
    (root / "source-tree.txt").write_bytes(git(workspace, "ls-tree", "-r", "--full-tree", SOURCE))
    (root / "workflow-only.patch").write_bytes(git(workspace, "diff", "--binary", SOURCE, head))
    subprocess.run(["git", "checkout", "--detach", SOURCE], cwd=workspace, check=True)
    guard(root, workspace, "before-setup")
    with (root / "source-mechanisms.tar").open("wb") as archive:
        subprocess.run(["git", "archive", "--format=tar", SOURCE, *MECHANISMS], cwd=workspace, stdout=archive, check=True)
    (root / "targets.txt").write_text("\n".join(CASES) + "\n", encoding="utf-8")
    (root / "prebuild-targets.txt").write_text("\n".join(PREBUILD) + "\n", encoding="utf-8")
    save(root / "required-cases.json", CASES)
    save(root / "case-caps.json", CASE_CAPS)
    save(root / "consumer-declarations.json", DECLARATIONS)
    save(root / "support-labels.json", {"fixture_labels": sorted(FIXTURES), "service_labels": sorted(SERVICES)})
    with Path(os.environ["GITHUB_ENV"]).open("a") as environment:
        environment.write(f"TESTED_SHA={SOURCE}\nLEGION_BASE_SHA={BASE}\n")
    (root / "setup-log.sh").write_text(
        'if [[ "${I7439_SETUP_LOG_ACTIVE:-}" != 1 ]]; then\n'
        '  export I7439_SETUP_LOG_ACTIVE=1\n'
        '  exec > >(tee -a "${PROOF_DIR:?}/setup-bazel.log") 2>&1\n'
        'fi\n', encoding="utf-8")
    print(f"Checked source {SOURCE}, tree {TREE}, sole parent of observed workflow {head}.")


def comparison(root, workspace):
    declarations = runpy.run_path(str(workspace / "bazel/stage-change-base.py"))["declarations"](workspace / "MODULE.bazel")
    dependencies = (root / "comparison-base-deps.labels").read_text().splitlines()
    snapshots, reachable, references = [], set(), []
    tokens = ("LEGION_BASE_SHA", "LEGION_BASE_SNAPSHOTS", "LEGION_BASE_REQUIRED", "stage-change-base")
    for name, declaration in declarations.items():
        path = root / "change-base" / (name + ".tar")
        with tarfile.open(path) as archive:
            manifest = json.load(archive.extractfile("snapshot.json"))
        require(manifest == {"commit": BASE, **declaration}, f"Wrong comparison-base snapshot: {name}")
        snapshots.append({"repository": name, "path": path.relative_to(root).as_posix(),
                          "sha256": digest(path), "manifest": manifest})
    for dependency in dependencies:
        repository = dependency.partition("//")[0].rsplit("+", 1)[-1].lstrip("@")
        if repository in declarations or repository in ("testsleep_base", "moves_since_base", "pmdoc_base_proxy"):
            reachable.add(repository)
        normalized = label(dependency)
        if not normalized.startswith("//") or ":" not in normalized:
            continue
        package, name = normalized[2:].split(":", 1)
        path = workspace / package / name
        if path.suffix not in (".go", ".bzl", ".sh", ".py", ".ts", ".js", ".cjs", ".mjs"):
            continue
        if not path.is_file() or not path.resolve().is_relative_to(workspace):
            continue
        matches = [{"line": number, "text": line} for number, line in enumerate(path.read_text().splitlines(), 1)
                   if any(token in line for token in tokens)]
        if matches:
            references.append({"label": dependency, "path": path.relative_to(workspace).as_posix(),
                               "sha256": digest(path), "matches": matches})
    save(root / "comparison-base-trace.json", {
        "source_sha": SOURCE, "comparison_base": BASE,
        "dependency_labels_sha256": digest(root / "comparison-base-deps.labels"),
        "source_reference_trace_sha256": digest(root / "comparison-base-source-trace.txt"),
        "dependency_count": len(dependencies), "reachable_comparison_repositories": sorted(reachable),
        "input_source_references": references, "snapshots": snapshots,
        "boundary": "Unconfigured dependency labels and source references, not proof that a case executes a reader. All MODULE change_base snapshots are staged once before repository resolution, including repository-rule inputs outside the target dependency listing.",
    })
    print(f"Retained comparison-base trace for {len(dependencies)} dependency labels and {len(snapshots)} staged snapshots.")


def resources(root, workspace):
    guard(root, workspace, "after-setup")
    shutil.copyfile(Path.home() / ".bazelrc", root / "setup.bazelrc")
    meminfo = Path("/proc/meminfo").read_text()
    cgroup = Path("/proc/self/cgroup").read_text()
    (root / "runner-meminfo.txt").write_text(meminfo)
    (root / "runner-cgroup.txt").write_text(cgroup)
    affinity = sorted(os.sched_getaffinity(0))
    memory = int(next(line.split()[1] for line in meminfo.splitlines() if line.startswith("MemTotal:"))) * 1024
    cpus = len(affinity)
    limits = []
    for line in cgroup.splitlines():
        if not line.startswith("0::"):
            continue
        relative = PurePosixPath(line[3:])
        require(".." not in relative.parts, "The runner's cgroup path leaves the cgroup mount")
        directory = Path("/sys/fs/cgroup") / str(relative).lstrip("/")
        while True:
            row = {"path": str(directory)}
            for name in ("cpu.max", "memory.max"):
                path = directory / name
                if path.is_file():
                    row[name] = path.read_text().strip()
            if "cpu.max" in row:
                quota, period = row["cpu.max"].split()
                if quota != "max":
                    cpus = min(cpus, math.floor(int(quota) / int(period)))
            if row.get("memory.max", "max") != "max":
                memory = min(memory, int(row["memory.max"]))
            limits.append(row)
            if directory == Path("/sys/fs/cgroup"):
                break
            directory = directory.parent
    memory_mb = memory // (2 * 1024 * 1024)
    state_path = workspace / "bazel/clickhouse/state.bzl"
    state_source = state_path.read_text()
    state_resources_match = 'return {"cpu": 2, "memory": 1500}' in state_source
    state_resources_match = state_resources_match and 'resource_set = _resources' in state_source
    state_resources_match = state_resources_match and 'execution_requirements = {"block-network": "1"}' in state_source
    budget_ok = cpus >= STATE_RESOURCES["cpu"] and memory_mb >= max(MINIMUM_MEMORY_MB, STATE_RESOURCES["memory"])
    save(root / "runner-resources.json", {
        "runner_os": os.environ.get("RUNNER_OS"), "runner_arch": os.environ.get("RUNNER_ARCH"),
        "runner_name": os.environ.get("RUNNER_NAME"), "cpu_affinity": affinity, "cgroup_limits": limits,
        "available_memory_bytes": memory, "bazel_jobs": cpus, "bazel_cpu": cpus,
        "bazel_memory_mb": memory_mb, "memory_fraction": "1/2", "local_test_jobs": 1,
        "minimum_consumer_memory_mb": MINIMUM_MEMORY_MB, "state_action_resources": STATE_RESOURCES,
        "state_declaration_sha256": digest(state_path), "state_resources_match": state_resources_match,
        "budget_satisfies_reservations": budget_ok,
    })
    require(state_resources_match, "The pinned state action no longer declares CPU 2 / memory 1500 / block-network")
    require(budget_ok, f"Runner budget {cpus} CPU / {memory_mb} MiB cannot satisfy state CPU 2 / memory 1500 and consumer memory {MINIMUM_MEMORY_MB}")
    with Path(os.environ["GITHUB_ENV"]).open("a") as environment:
        environment.write(f"BAZEL_CPUS={cpus}\nBAZEL_MEMORY_MB={memory_mb}\n")
    print(f"Runner budget: {cpus} CPU(s), {memory_mb} MiB for Bazel; largest consumer {MINIMUM_MEMORY_MB} MiB; state actions CPU 2 / memory 1500; one test at a time.")


def record(root, workspace, phase):
    out = root / phase
    out.mkdir(parents=True, exist_ok=True)
    environment = dict(os.environ, BEP_DIR=str(out))
    run_id = "/".join(os.environ[key] for key in ("GITHUB_REPOSITORY", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_JOB"))
    result = subprocess.run([
        "bash", str(workspace / ".github/scripts/ci-build-and-test.sh"), "record", "github-actions", run_id + "/" + phase,
    ], cwd=workspace, env=environment, check=False)
    (out / "result-reader.exit").write_text(str(result.returncode) + "\n")
    state = Path(os.environ["RUNNER_TEMP"]) / "ci-build-and-test"
    if state.is_dir():
        destination = out / "bazel-state"
        destination.mkdir(exist_ok=True)
        for path in state.iterdir():
            if path.is_file():
                shutil.copyfile(path, destination / path.name)
    before = Path(os.environ["RUNNER_TEMP"]) / "oom-kills-before"
    if before.is_file():
        shutil.copyfile(before, out / "oom-kills-before")
        with (out / "oom-kills.json").open("wb") as report:
            subprocess.run(["bash", str(workspace / ".github/scripts/ci-oom-kills.sh"), str(before)],
                           cwd=workspace, stdout=report, check=False)
    return result.returncode


def collect(root, workspace, phase=None):
    errors, outputs, copied, xml_index, actions, configured, completed, results, summaries = [], [], {}, {}, [], [], [], [], []
    target_roots = {}
    if phase != "prebuild":
        retained = root / "prebuild-collection.json"
        if retained.is_file():
            prebuild = load(retained)
            errors.extend(prebuild["errors"])
            outputs.extend(prebuild["outputs"])
            copied.update((row["path"], row) for row in prebuild["manifest"])
            actions.extend(prebuild["actions"])
            configured.extend(prebuild["configured"])
            completed.extend(prebuild["completed"])
            results.extend(prebuild["results"])
            summaries.extend(prebuild["summaries"])
        else:
            errors.append("Missing immediate prebuild artifact collection")

    def copy_once(source_path, destination):
        source_path = source_path.resolve()
        key = str(destination.relative_to(root))
        if key in copied:
            require(copied[key]["source"] == str(source_path), f"Two sources claim artifact {key}")
            return copied[key]
        destination.parent.mkdir(parents=True, exist_ok=True)
        with source_path.open("rb") as incoming, destination.open("xb") as outgoing:
            shutil.copyfileobj(incoming, outgoing)
        row = {"source": str(source_path), "path": key, "sha256": digest(destination), "bytes": destination.stat().st_size}
        copied[key] = row
        return row

    logs_file = root / "testlogs-path"
    if phase != "prebuild" and logs_file.is_file():
        base = Path(logs_file.read_text().strip())
        for target in CASES:
            directory = (base / target[2:].replace(":", "/")).resolve()
            target_roots[target] = directory
            if not directory.is_dir():
                continue
            for parent, directories, files in os.walk(directory, followlinks=False):
                for name in directories:
                    if (Path(parent) / name).is_symlink():
                        errors.append(f"Uncollected directory symlink in exact testlogs: {Path(parent) / name}")
                for name in files:
                    path = Path(parent) / name
                    try:
                        require(path.resolve().is_relative_to(directory), f"Artifact leaves exact testlogs: {path}")
                        copy_once(path, root / "test/testlogs" / target[2:].replace(":", "/") / path.relative_to(directory))
                    except (OSError, ValueError) as error:
                        errors.append(str(error))
    for phase in (("prebuild",) if phase == "prebuild" else ("test",)):
        bep = root / phase / "bep.json"
        if not bep.is_file():
            bep = root / phase / "build.json"
        if not bep.is_file():
            errors.append(f"Missing {phase} BEP")
            continue
        with bep.open(encoding="utf-8") as stream:
            for number, line in enumerate(stream, 1):
                try:
                    event = json.loads(line)
                    configured_id = event.get("id", {}).get("targetConfigured")
                    if configured_id:
                        configured.append({"phase": phase, "label": label(configured_id.get("label", "")),
                                           "identity": configured_id, "configured": event.get("configured", {})})
                    completed_id = event.get("id", {}).get("targetCompleted")
                    if completed_id:
                        completed.append({"phase": phase, "label": label(completed_id.get("label", "")),
                                          "identity": completed_id, "completed": event.get("completed", {})})
                    summary_id = event.get("id", {}).get("testSummary")
                    if summary_id:
                        summaries.append({"phase": phase, "label": label(summary_id.get("label", "")),
                                          "identity": summary_id, "summary": event.get("testSummary", {})})
                    action = event.get("action", {})
                    if action.get("type") == "ClickHouseState":
                        owner = event.get("id", {}).get("actionCompleted", {}).get("label") or action.get("label", "")
                        actions.append({"phase": phase, "label": label(owner), "id": event.get("id"), "action": action})
                        for name in ("stdout", "stderr"):
                            output = action.get(name, {})
                            uri = output.get("uri")
                            if not uri:
                                continue
                            try:
                                location = urlsplit(uri)
                                require(location.scheme == "file" and not location.netloc,
                                        f"Expected a local fixture action log, received {uri!r}")
                                path = Path(unquote(location.path))
                                row = copy_once(path, root / phase / "fixture-logs" / hashlib.sha256(uri.encode()).hexdigest() / name)
                                outputs.append({**row, "phase": phase, "label": label(owner), "uri": uri, "name": name})
                            except (OSError, ValueError) as error:
                                errors.append(f"{phase} {label(owner)} {name}: {error}")
                    result_id = event.get("id", {}).get("testResult")
                    if not result_id:
                        continue
                    target = label(result_id.get("label", ""))
                    results.append({"phase": phase, "label": target, "identity": result_id,
                                    "result": event.get("testResult", {})})
                    for output in event.get("testResult", {}).get("testActionOutput", []):
                        uri = output.get("uri", "")
                        location = urlsplit(uri)
                        require(location.scheme == "file" and not location.netloc,
                                f"Expected a local executed artifact, received {uri!r}")
                        path = Path(unquote(location.path)).resolve()
                        directory = target_roots.get(target)
                        require(directory is not None and path.is_relative_to(directory) and path.is_file(),
                                f"Artifact unavailable beneath {target}'s exact testlogs: {uri}")
                        row = copy_once(path, root / "test/testlogs" / target[2:].replace(":", "/") / path.relative_to(directory))
                        outputs.append({**row, "phase": phase, "label": target, "identity": result_id,
                                        "uri": uri, "name": output.get("name")})
                        if output.get("name") == "test.xml":
                            require(uri not in xml_index or xml_index[uri] == row["path"], "Ambiguous XML URI")
                            xml_index[uri] = row["path"]
                except (OSError, ValueError, TypeError, AttributeError) as error:
                    errors.append(f"{phase} BEP line {number}: {error}")
    if phase == "prebuild":
        save(root / "prebuild-collection.json", {
            "errors": errors, "outputs": outputs, "manifest": list(copied.values()),
            "actions": actions, "configured": configured, "completed": completed,
            "results": results, "summaries": summaries,
        })
        (root / "prebuild/collection.exit").write_text(str(int(bool(errors))) + "\n")
        for error in errors:
            print(error, file=sys.stderr)
        print(f"Immediately retained {len(copied)} available prebuild fixture logs and {len(actions)} action events.")
        return int(bool(errors))
    (root / "test").mkdir(exist_ok=True)
    save(root / "test/test-xml-index.json", {uri: str(Path(path).relative_to("test")) for uri, path in xml_index.items()})
    save(root / "collected-outputs.json", outputs)
    save(root / "artifact-manifest.json", sorted(copied.values(), key=lambda row: row["path"]))
    save(root / "fixture-actions.json", actions)
    save(root / "configured-test-targets.json", configured)
    save(root / "completed-targets.json", completed)
    save(root / "raw-test-results.json", results)
    save(root / "raw-test-summaries.json", summaries)
    save(root / "collection-errors.json", errors)
    try:
        guard(root, workspace, "after-test")
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        errors.append(str(error))
        save(root / "collection-errors.json", errors)
    for error in errors:
        print(error, file=sys.stderr)
    print(f"Retained {len(copied)} raw files and {len(outputs)} advertised outputs from {len(CASES)} exact testlog directories.")
    return int(bool(errors))


def qualify(root, workspace):
    save(root / "qualification-status.json", {"qualified": False, "reason": "Qualification incomplete; failed, missing, interrupted or timed-out phases do not qualify."})
    guard(root, workspace, "before-qualification")
    identity = load(root / "source-identity.json")
    event = load(root / "push-event.json")
    run = load(root / "run-identity.json")
    require(identity["source_sha"] == SOURCE and identity["source_tree"] == TREE
            and identity["workflow_parents"] == [SOURCE] and identity["comparison_base"] == BASE,
            "The source identity differs from the pinned candidate")
    require(identity["workflow_head"] == event["after"] == event["head_commit"]["id"]
            == run["push_head"] == run["workflow_sha"] == os.environ["GITHUB_SHA"], "Workflow head identities differ")
    require(identity["workflow_tree"] == event["head_commit"]["tree_id"], "Workflow tree identities differ")
    require(event["ref"] == run["ref"] == "refs/heads/" + BRANCH and run["event"] == "push", "The event is not the scratch push")
    require(run["attempt"] == os.environ["GITHUB_RUN_ATTEMPT"] == "1", "A hosted workflow rerun does not qualify")
    require(load(root / "required-cases.json") == CASES, "The required-case declaration differs from the original case lists")
    require(load(root / "case-caps.json") == CASE_CAPS, "The case-cap map differs from the original caps")
    require(load(root / "consumer-declarations.json") == DECLARATIONS, "The original consumer declarations changed")
    require(load(root / "support-labels.json") == {"fixture_labels": sorted(FIXTURES), "service_labels": sorted(SERVICES)},
            "The fixture or service declarations changed")
    require((root / "targets.txt").read_text().splitlines() == list(CASES), "The selected labels differ from the original consumers")
    require((root / "prebuild-targets.txt").read_text().splitlines() == PREBUILD, "The single prebuild target list changed")
    require((Path.home() / ".bazelrc").read_bytes() == (root / "setup.bazelrc").read_bytes(),
            "The checked source's installed Bazel configuration changed")
    resources_data = load(root / "runner-resources.json")
    require(resources_data.get("budget_satisfies_reservations") is True
            and resources_data.get("bazel_cpu", 0) >= STATE_RESOURCES["cpu"]
            and resources_data.get("bazel_memory_mb", 0) >= max(MINIMUM_MEMORY_MB, STATE_RESOURCES["memory"])
            and resources_data.get("state_action_resources") == STATE_RESOURCES
            and resources_data.get("state_resources_match") is True
            and resources_data.get("state_declaration_sha256") == digest(workspace / "bazel/clickhouse/state.bzl")
            and resources_data.get("local_test_jobs") == 1, "Runner resources do not satisfy the unchanged declarations")
    require(load(root / "collection-errors.json") == [], "Raw artifact collection recorded errors")
    require((root / "comparison-base.exit").read_text().strip() == "0", "Comparison-base staging or tracing failed")
    base_trace = load(root / "comparison-base-trace.json")
    require(base_trace.get("source_sha") == SOURCE and base_trace.get("comparison_base") == BASE
            and base_trace.get("dependency_labels_sha256") == digest(root / "comparison-base-deps.labels")
            and base_trace.get("source_reference_trace_sha256") == digest(root / "comparison-base-source-trace.txt"),
            "The comparison-base trace changed")
    for snapshot in base_trace["snapshots"]:
        require(digest(root / snapshot["path"]) == snapshot["sha256"]
                and snapshot["manifest"]["commit"] == BASE, "A staged comparison-base snapshot changed")
    for name in ("collection.exit", "result-reader-tee.exit", "collection-tee.exit"):
        require((root / "prebuild" / name).read_text().strip() == "0", "Immediate prebuild log retention failed")
    for name in ("before-setup", "after-setup", "before-prebuild", "before-test", "after-test"):
        require(load(root / f"source-{name}.json")["clean_expected_source"] is True, f"Missing clean source guard: {name}")
        require((root / f"source-{name}.head").read_text().strip() == SOURCE
                and (root / f"source-{name}.tree").read_text().strip() == TREE
                and not (root / f"source-{name}.status").read_bytes()
                and not (root / f"source-{name}.patch").read_bytes(), f"Source changed at {name}")
    recipes = load(root / "recipe-identities.json")
    require(len(recipes) == 2 and {(row["path"], row["retained"]) for row in recipes}
            == {(WORKFLOW, "recipe.yaml"), (HELPER, "proof.py")}, "Missing or repeated recipe identity")
    for recipe in recipes:
        path = root / recipe["retained"]
        require(digest(path) == recipe["sha256"] and path.read_bytes()
                == git(workspace, "show", identity["workflow_head"] + ":" + recipe["path"]), "Recipe identity changed")
    run_id = "/".join(os.environ[key] for key in ("GITHUB_REPOSITORY", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_JOB"))
    records = {}
    for phase, command in (("prebuild", "build"), ("test", "test")):
        out = root / phase
        record_data = load(out / "ci-failed-targets.json")
        require(record_data.get("version") == 1 and record_data.get("producer") == "github-actions"
                and record_data.get("run_id") == run_id + "/" + phase, f"Wrong {phase} result producer or run")
        require(record_data.get("head_sha") == SOURCE == os.environ["TESTED_SHA"]
                and record_data.get("base_sha") == BASE, f"Wrong {phase} source")
        require(record_data.get("command") == command and record_data.get("termination") == "exited"
                and record_data.get("exit_code") == 0 and record_data.get("event_file") == "complete",
                f"{phase} did not finish successfully with a complete BEP; timeout or interruption is unqualified")
        require(not record_data.get("failed_targets") and not record_data.get("unjudged_targets"), f"{phase} has failed or unjudged targets")
        for path in (out / "phase.exit", out / "process.exit", out / "log-tee.exit", out / "result-reader.exit",
                     out / f"bazel-state/{command}.exit"):
            require(path.read_text().strip() == "0", f"Nonzero independent exit: {path}")
        for path in (out / "bazel.log", out / f"{command}-exec.binpb.zst"):
            require(path.is_file() and path.stat().st_size > 0, f"Missing full process log or execution log: {path}")
        records[phase] = record_data
    actions = load(root / "fixture-actions.json")
    require(len(actions) == len(FIXTURES) and {row["label"] for row in actions} == FIXTURES,
            "The prebuild did not report exactly one action per original ClickHouseState fixture")
    require(all(row["phase"] == "prebuild" and row["action"].get("success") is True
                and row["action"].get("exitCode", 0) == 0
                and row["id"].get("actionCompleted", {}).get("configuration", {}).get("id")
                for row in actions), "A fixture action failed, lacks configuration or ran again in the test phase")
    completed = load(root / "completed-targets.json")
    for target in PREBUILD:
        rows = [row for row in completed if row["phase"] == "prebuild" and row["label"] == target
                and not row["identity"].get("aspect")]
        require(len(rows) == 1 and rows[0]["completed"].get("success") is True
                and rows[0]["identity"].get("configuration", {}).get("id"),
                f"Missing unique successful configured prebuild completion: {target}")
    configured = load(root / "configured-test-targets.json")
    for target, declaration in DECLARATIONS.items():
        for phase in ("prebuild", "test"):
            rows = [row for row in configured if row["phase"] == phase and row["label"] == target]
            require(len(rows) == 1, f"The {phase} BEP does not configure exactly one original public target: {target}")
            require(set(rows[0]["configured"].get("tag", [])) == set(declaration["tags"]),
                    f"The configured {phase} target changed its original tags, resources, deadline or block-network requirement: {target}")
            require(rows[0]["configured"].get("testSize") == declaration["size"].upper(),
                    f"The configured {phase} test size changed: {target}")
    raw_results = load(root / "raw-test-results.json")
    require(len(raw_results) == len(CASES) and {row["label"] for row in raw_results} == set(CASES)
            and all(row["phase"] == "test" for row in raw_results), "The raw BEP does not contain one execution per original label")
    for row in raw_results:
        result, coordinate = row["result"], row["identity"]
        require(tuple(coordinate.get(key) for key in ("run", "shard", "attempt")) == (1, 1, 1)
                and coordinate.get("configuration", {}).get("id")
                and result.get("status") == "PASSED" and not result.get("cachedLocally")
                and not result.get("executionInfo", {}).get("cachedRemotely")
                and result.get("executionInfo", {}).get("strategy") == "linux-sandbox"
                and result.get("executionInfo", {}).get("exitCode", 0) == 0,
                f"{row['label']} lacks a complete, uncached first passing linux-sandbox attempt")
    raw_summaries = load(root / "raw-test-summaries.json")
    require(len(raw_summaries) == len(CASES) and {row["label"] for row in raw_summaries} == set(CASES)
            and all(row["phase"] == "test" and row["summary"].get("overallStatus") == "PASSED"
                    and not row["summary"].get("totalNumCached") for row in raw_summaries),
            "The raw BEP has missing, repeated, cached, failing or flaky test summaries")
    record_data = records["test"]
    summaries, attempts = record_data.get("test_summaries", []), record_data.get("test_attempts", [])
    require(record_data.get("tests_judged") == len(CASES) and len(summaries) == len(attempts) == len(CASES),
            "Expected every original label judged and exactly one attempt per label")
    require({row.get("label") for row in summaries} == set(CASES)
            and all(row.get("status") == "PASSED" for row in summaries), "The original labels did not all pass")
    require({row.get("label") for row in attempts} == set(CASES), "An original label is missing or an extra attempt ran")
    outputs = load(root / "collected-outputs.json")
    for action in actions:
        for name in ("stdout", "stderr"):
            uri = action["action"].get(name, {}).get("uri")
            if uri:
                require(any(row["phase"] == "prebuild" and row["label"] == action["label"]
                            and row["name"] == name and row["uri"] == uri for row in outputs),
                        f"Missing immediately retained fixture {name}: {action['label']}")
    manifest = load(root / "artifact-manifest.json")
    manifest_paths = {row["path"] for row in manifest}
    require(len(manifest_paths) == len(manifest)
            and all(row["path"] in manifest_paths for row in outputs), "An advertised raw artifact has no unique retained manifest entry")
    for row in manifest:
        require(digest(root / row["path"]) == row["sha256"], f"Retained raw artifact changed: {row['path']}")
    reader_path = workspace / ".github/scripts/ci-failed-targets.py"
    sys.dont_write_bytecode = True
    specification = importlib.util.spec_from_file_location("checked_ci_failed_targets", reader_path)
    reader = importlib.util.module_from_spec(specification)
    sys.modules[specification.name] = reader
    specification.loader.exec_module(reader)
    qualified = []
    for attempt in attempts:
        target = attempt["label"]
        summary = next(row for row in summaries if row["label"] == target)
        raw = next(row for row in raw_results if row["label"] == target)
        raw_summary = next(row for row in raw_summaries if row["label"] == target)
        require(attempt.get("configuration") == summary.get("configuration")
                == raw["identity"]["configuration"]["id"] == raw_summary["identity"].get("configuration", {}).get("id")
                and tuple(attempt.get(key) for key in ("run", "shard", "attempt")) == (1, 1, 1)
                and attempt.get("status") == "PASSED" and attempt.get("cached") is False
                and attempt.get("case_evidence") == "reported_cases" and not attempt.get("case_signals"),
                f"{target} was cached, retried, skipped, failed, empty or unjudged")
        reports = {}
        for name in ("test.xml", "test.log"):
            matches = [row for row in outputs if row["phase"] == "test" and row["label"] == target and row["name"] == name
                       and row["uri"] == attempt.get("outputs", {}).get(name) and row.get("identity") == raw["identity"]]
            require(len(matches) == 1, f"Missing or ambiguous exact {name} for {target}")
            reports[name] = root / matches[0]["path"]
        xml = reports["test.xml"]
        require((root / "test" / attempt["xml_path"]).resolve() == xml.resolve(), "The reader indexed another XML report")
        with xml.open("rb") as report:
            tree = reader.ET.parse(report, parser=reader.ET.XMLParser(target=reader.ReportTree())).getroot()
        xml_cases = list(tree.iter("testcase"))
        require(xml_cases and all(not any(child.tag in reader.CASE_TAGS for child in node) for node in xml_cases),
                f"{target} has a skipped, failing or flaky XML case")
        require({node.get("name", "").split("/", 1)[0] for node in xml_cases} == set(CASES[target]),
                f"{target} reports an unexpected top-level case or subcase parent")
        environment = dict(os.environ, GO_TEST_WRAP_TESTV="1", TEST_TARGET=target, XML_OUTPUT_FILE=str(xml))
        subprocess.run([
            "bash", str(workspace / "bazel/go/required-cases-check.sh"), "--name", "i7439-storestate-proof",
            "--cases", str(root / "required-cases.json"), "--", str(reports["test.log"]),
        ], cwd=workspace, env=environment, check=True)
        directory = root / "test/testlogs" / target[2:].replace(":", "/")
        case_records = {}
        for path in directory.rglob("go-*.jsonl"):
            if path.parent.name == "casecap":
                name = "casecap/" + path.name
                require(name not in case_records, f"Repeated raw public-wrapper case-cap record for {target}")
                case_records[name] = (path.relative_to(root).as_posix(), path.read_bytes())
        for path in directory.rglob("outputs.zip"):
            with zipfile.ZipFile(path) as archive:
                names = archive.namelist()
                require(len(names) == len(set(names)), f"Repeated undeclared-output ZIP member for {target}")
                for name in names:
                    member = PurePosixPath(name)
                    if member.parent.as_posix() == "casecap" and member.match("go-*.jsonl"):
                        data = archive.read(name)
                        if name in case_records:
                            require(case_records[name][1] == data, "The ZIP and raw Go record differ")
                        else:
                            case_records[name] = (path.relative_to(root).as_posix() + ":" + name, data)
        require(len(case_records) == 1, f"{target} lacks a unique public-wrapper Go case-cap record")
        case_path, data = next(iter(case_records.values()))
        rows = [json.loads(line) for line in data.decode("utf-8").splitlines()]
        require(rows and rows[-1] == {"complete": True}, f"{target} has no complete framed case-cap footer")
        seen, observed_cases = set(), []
        for row in rows[:-1]:
            require(isinstance(row, dict) and {"case", "status", "seconds"} <= row.keys()
                    and row.keys() <= {"case", "status", "seconds", "wait"}, f"Malformed framed case-cap row for {target}")
            case = row["case"]
            require(isinstance(case, str) and case in CASE_CAPS[target] and case not in seen and row["status"] == "pass",
                    f"{target} has a repeated, unexpected, skipped or failing framed top-level case")
            seen.add(case)
            seconds, wait = row["seconds"], row.get("wait", 0)
            cap = CASE_CAPS[target][case]
            require(type(seconds) in (int, float) and math.isfinite(seconds) and seconds >= 0
                    and type(wait) in (int, float) and math.isfinite(wait) and 0 <= wait <= seconds
                    and seconds - wait <= cap, f"The original {cap}s cap was not satisfied for {target}: {case}")
            observed_cases.append({"case": case, "cap_seconds": cap, "seconds": seconds, "wait": wait})
        require(seen == set(CASES[target]), f"{target} lacks original framed top-level cases: {sorted(set(CASES[target]) - seen)}")
        qualified.append({"label": target, "cases": observed_cases, "run": 1, "shard": 1, "attempt": 1,
                          "cached": False, "xml": xml.relative_to(root).as_posix(), "case_record": case_path,
                          "declaration": DECLARATIONS[target]})
    save(root / "qualified-proof.json", {
        **identity, "run_id": run_id, "labels": qualified, "fixture_actions": actions,
        "fixture_labels": sorted(FIXTURES), "service_labels": sorted(SERVICES), "comparison_base_trace": base_trace,
        "evidence_boundary": "All declared original public consumers and ClickHouseState actions at the clean first-parent candidate on this hosted run only. BEP action events establish fixture action success and configuration; fixture spawn strategy and isolation evidence comes from the checked setup/sandbox configuration and retained prebuild/build-exec.binpb.zst, not BEP action events alone. No full-gate, PR-head, suite-expansion, isolation escape-probe, timing ratchet or unchanged-NATS rerun claim. The hosted safety deadline is not a runtime forecast; any timeout is unqualified.",
    })
    save(root / "qualification-status.json", {"qualified": True, "labels": len(qualified),
                                             "cases": sum(len(row["cases"]) for row in qualified),
                                             "fixture_actions": len(actions), "services": len(SERVICES)})
    print(f"Qualified {len(qualified)} uncached first-attempt public-wrapper passes, {sum(len(row['cases']) for row in qualified)} original top-level cases, {len(actions)} successful prebuild fixture actions and {len(SERVICES)} service variants.")
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("source", "comparison", "resources", "guard", "record", "collect", "qualify"))
    parser.add_argument("name", nargs="?")
    parser.add_argument("--root", type=Path, default=os.environ.get("PROOF_DIR"))
    parser.add_argument("--workspace", type=Path, default=os.environ.get("GITHUB_WORKSPACE"))
    args = parser.parse_args()
    require(args.root is not None and args.workspace is not None, "Set PROOF_DIR and GITHUB_WORKSPACE, or pass their path options")
    root, workspace = args.root.resolve(), args.workspace.resolve()
    if args.action == "guard":
        require(args.name in ("before-prebuild", "before-test", "after-proof"), "Unknown source guard")
        guard(root, workspace, args.name)
        return 0
    if args.action == "record":
        require(args.name in ("prebuild", "test"), "Choose prebuild or test result recording")
        return record(root, workspace, args.name)
    if args.action == "collect":
        require(args.name in (None, "prebuild"), "Choose immediate prebuild or post-test artifact collection")
        return collect(root, workspace, args.name)
    require(args.name is None, "This action takes no phase or guard name")
    return globals()[args.action](root, workspace) or 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, KeyError, TypeError, AttributeError, zipfile.BadZipFile, subprocess.CalledProcessError) as error:
        print(f"i7439-storestate-proof: {error}", file=sys.stderr)
        sys.exit(1)
