#!/usr/bin/env python3
"""Retain and qualify unchanged first-parent user-namespace public wrappers."""

import argparse
import hashlib
import importlib.util
import json
import math
import os
from pathlib import Path, PurePosixPath
import runpy
import shutil
import subprocess
import sys
import tarfile
from urllib.parse import unquote, urlsplit
import zipfile

SOURCE = "6d288c5052f15dc81cd48636469f04c3a80a4173"
TREE = "a1577b13ba4d71a05f158bd8f8c4a2dd6294e04a"
BASE = "6a0183455203069d558b678318b6fc2754664e59"
BRANCH = "scratch/i7439-userns-wrappers-6d28"
WORKFLOW = ".github/workflows/i7439-storestate-proof.yaml"
HELPER = ".github/scripts/i7439-storestate-proof.py"
LAUNCHER = "//packages/daemon/internal/launcher:launcher_test"
GO_TARGETS = tuple(LAUNCHER + (f"_shard_{index + 1}" if index else "") for index in range(8))
BROWSER_TARGETS = {
    "//packages/dispatch:e2e_chromium_alone": ("chromium-alone", 4, "medium", "long"),
    "//packages/dispatch:e2e_chromium_bus": ("chromium-bus", 2, "small", "short"),
    "//packages/dispatch:e2e_embedder": ("chromium", 2, "small", "short"),
    "//packages/dispatch:e2e_firefox_alone": ("firefox-alone", 3, "medium", "moderate"),
    "//packages/dispatch:e2e_webkit_alone": ("webkit-alone", 4, "medium", "moderate"),
}
BUN_TARGET = "//packages/pi-legion:bun_test_judge_docker"
TARGETS = [*GO_TARGETS, *BROWSER_TARGETS, BUN_TARGET]
SERVICES = {"//bazel/postgres:server"}
PREBUILD = [*TARGETS, *sorted(SERVICES)]
DECLARATIONS = {}
for index, target in enumerate(GO_TARGETS):
    DECLARATIONS[target] = {
        "rule_class": "service_test", "report_kind": "rules_go-shard", "size": "medium", "timeout": "moderate",
        "tags": ["block-network", "go-case-cap", "no-remote-exec", "requires-userns", "x86_64"],
        "args": ["--shard", str(index), "8", "$(rootpath :launcher_test_inner)", "-test.paniconexit0"],
        "deadline_seconds": [], "services": sorted(SERVICES), "shard_index": index, "shards": 8,
        "target_compatible_with": [], "exec_compatible_with": [], "race": "on",
        "tools": ["git", "jj", "postgresql_server", "watchman"],
        "case_caps": "bazel/casecap/fragments/packages/daemon/internal/launcher/launcher_test.tsv",
    }
for target, (project, cpu, size, timeout) in BROWSER_TARGETS.items():
    name = target.split(":", 1)[1]
    arguments = ["$(rlocationpath @bun//:bun)", "$(rlocationpath @bun_checkout//:members.txt)",
                 "packages/dispatch", "--overlay", "$(rlocationpath //packages/contracts:api_generated)"]
    if name in ("e2e_chromium_bus", "e2e_embedder"):
        arguments += ["--runfile-kinds", f"$(rlocationpath :{name}_runfile_kinds)"]
    arguments += ["--", "e2e/tools/dispatch-browser-built-inputs.sh", "--web-dist", "$(rlocationpath :web_dist)",
                  "--binaries", "$(rlocationpath //packages/envoy:dispatch_e2e_binaries)",
                  "--", "e2e/sealed-browser-run.sh", "embedder" if name == "e2e_embedder" else project]
    DECLARATIONS[target] = {
        "rule_class": "sh_test", "report_kind": "playwright", "size": size, "timeout": timeout,
        "tags": (["browser"] if project in ("firefox-alone", "webkit-alone") else [])
                + ["bun-runner", f"cpu:{cpu}"]
                + (["e2e-project:" + project] if name != "e2e_embedder" else [])
                + ["no-remote-exec", "requires-userns", "x86_64"],
        "args": arguments, "deadline_seconds": [], "services": [],
        "target_compatible_with": [], "exec_compatible_with": [],
        "tools": ["node", "playwright_" + (project.split("-", 1)[0] if project != "chromium" else "chromium"), "postgresql_server"],
        "project": project, "cpu": cpu,
    }
DECLARATIONS[BUN_TARGET] = {
    "rule_class": "sh_test", "report_kind": "bun-junit", "size": "small", "timeout": "short",
    "tags": ["block-network", "bun-case-cap", "bun-runner", "deadline:60", "no-remote-exec", "requires-userns", "x86_64"],
    "args": ["60", "$(rootpath //bazel/tools:with-tools.sh)", "$(rlocationpath @bun//:bun)",
             "$(rlocationpath @bun_checkout//:members.txt)", "packages/pi-legion", "--junit", "--case-cap-checker",
             "$(rlocationpath //bazel/casecap:check)", "-", "$(rlocationpath //bazel/bun:case-caps.ts)",
             "--overlay", "$(rlocationpath //packages/contracts:api_generated)", "--git-index",
             "$(rlocationpath :bun_test_judge_docker_tracked)", "--runfile-kinds",
             "$(rlocationpath :bun_test_judge_docker_runfile_kinds)", "--", "bun", "test",
             "scripts/skill-scenarios/rig-judge-omp.test.ts"],
    "deadline_seconds": [60], "services": [], "case_caps": "default",
    "target_compatible_with": [], "exec_compatible_with": [],
    "bubblewrap": "$(rlocationpath @bubblewrap//:bwrap)",
}
NESTED_CASES = (
    "TestPIDOneLauncherCleansDetachedDescendants",
    "TestPIDOneLauncherReapsOrphansWhileRoleStaysResident",
    "TestPIDOneLauncherUsesConfiguredShutdownGrace",
    "TestARoleRunsInNamespacesOfItsOwn",
    "TestAReviewerRoleReadsTheRecordedHeadInTheIssueWorkspace",
    "TestAHelperOutsideItsParentsShardStillRuns",
)
KNOWN_SKIP_CASES = (
    "TestControllerPodMemoryGuardLiveSandbox",
    "TestIssuePodMemoryGuardLiveSandbox",
)
KNOWN_SKIP_REASONS = {
    "TestControllerPodMemoryGuardLiveSandbox": "the live test runs only where LEGION_MEMORY_GUARD_LIVE=1: it runs the controller pod's guard on this machine's own memory, as the container's first process",
    "TestIssuePodMemoryGuardLiveSandbox": "the live test runs only where LEGION_MEMORY_GUARD_LIVE=1: it runs an issue pod's guard on this machine's own memory, as the container's first process",
}
ORDINARY_SCOPE_DECISION = "ordinary-target-live-gate-skips-not-executed"
BUN_FILE = "packages/pi-legion/scripts/skill-scenarios/rig-judge-omp.test.ts"
BUN_CASES = [
    [BUN_FILE, "judge-omp", "a judge sees only its own directory, read-only, with its answer file and sessions writable"],
    [BUN_FILE, "judge-omp", "a run that does not end within the daemon's bound and omp's own ends the judge, naming both"],
    [BUN_FILE, "judge-omp", "a judge inspects and runs the loaded tag SKILL_SCENARIOS_JUDGE_IMAGE names"],
    [BUN_FILE, "judge-omp", "judge-image does not pull an image that is already present"],
    [BUN_FILE, "judge-omp", "an invalid Bubblewrap path does not fall back to Docker"],
    [BUN_FILE, "judge-omp", "a SKILL_SCENARIOS_JUDGE_IMAGE that does not end in the start of judge_image's digest is refused before any Docker call"],
    [BUN_FILE, "judge-omp", "on the gateway route", "a gateway judge starts on a token the host minted once, and the token file is gone after"],
    [BUN_FILE, "judge-omp", "on the gateway route", "the token file is the owner's alone while the judge runs"],
    [BUN_FILE, "judge-omp", "on the gateway route", "removes the token file when the judge fails, and starts no judge when the key command fails"],
]
CLOCK_SPECS = {
    "agent-workspace-budget.e2e.ts", "agent-workspace-timing.e2e.ts", "code-highlighting-timing.e2e.ts",
    "conversation-large.e2e.ts", "deep-documents.e2e.ts", "heavy-bodies.e2e.ts", "model-aid-latency.e2e.ts",
    "nested-directive.e2e.ts", "textarea-list-newline-timing.e2e.ts",
}
BROWSER_SPECS = {
    "chromium-alone": CLOCK_SPECS,
    "chromium-bus": {"answer-parties.bus.e2e.ts"},
    "chromium": {"search-tiers.e2e.ts"},
    "firefox-alone": {"heavy-bodies.e2e.ts"},
    "webkit-alone": {"heavy-bodies.e2e.ts"},
}
MINIMUM_CPUS = max(profile[1] for profile in BROWSER_TARGETS.values())
FIREFOX_PROFILE_BYTES = 4 * 64 * 2 ** 20
MECHANISMS = (
    ".bazelrc", ".bazelversion", ".bun-version", "MODULE.bazel", "MODULE.bazel.lock", ".github/ci-tools.yaml",
    ".github/actions/setup-bazel", ".github/scripts/ci-tools.sh", ".github/scripts/ci-build-and-test.sh",
    ".github/scripts/ci-failed-targets.py", ".github/scripts/ci-oom-kills.sh", ".github/workflows/ci.yaml",
    "bazel/go", "bazel/sh", "bazel/tools", "bazel/postgres", "bazel/bun", "bazel/casecap",
    "bazel/test-case-exceptions.tsv", "patches/rules_go-case-cap.patch", "patches/playwright@1.64.1.patch",
    "bazel/change_base.bzl", "bazel/stage-change-base.py", "bazel/change-base.sh", "bazel/change-base-archive.sh",
    "packages/daemon/internal/launcher", "packages/dispatch/BUILD.bazel", "packages/dispatch/package.json",
    "packages/dispatch/e2e/sealed-browser-run.sh", "packages/dispatch/e2e/name-files.sh",
    "packages/dispatch/e2e/name-files.hosts", "packages/dispatch/e2e/name-files.resolv.conf",
    "packages/dispatch/e2e/playwright.config.ts", "packages/dispatch/e2e/configurations.ts",
    "packages/dispatch/e2e/browser-profiles.ts", "packages/dispatch/e2e/tools",
    "packages/pi-legion/BUILD.bazel", "packages/pi-legion/scripts/skill-scenarios",
    "packages/test-fixtures/src/memory-root.ts",
)
NATIVE_READER = r'''
import { readFileSync } from "node:fs";
import { pathToFileURL } from "node:url";
const base = process.env.I7439_WORKSPACE;
const kind = process.env.I7439_KIND;
if (kind === "playwright") {
  const { reportRows } = await import(pathToFileURL(`${base}/packages/dispatch/e2e/tools/row-identity.ts`).href);
  const report = JSON.parse(readFileSync(process.env.I7439_REPORT, "utf8"));
  process.stdout.write(JSON.stringify({rows: reportRows(report), errors: report.errors ?? [], stats: report.stats ?? {}, config: report.config ?? {}}));
} else if (kind === "bun-junit") {
  const { junitCases } = await import(pathToFileURL(`${base}/packages/dispatch/e2e/tools/planted-fault.ts`).href);
  process.stdout.write(JSON.stringify(junitCases(readFileSync(process.env.I7439_REPORT, "utf8"))));
} else {
  throw new Error(`Unknown original report kind ${kind}`);
}
'''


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


def ordinary_live_inputs(root, workspace):
    observed = {
        "client_live_opt_in_absent": "LEGION_MEMORY_GUARD_LIVE" not in os.environ,
        "source_sha": SOURCE,
        "source_files": {name: digest(workspace / name) for name in (
            ".bazelrc", "packages/daemon/internal/launcher/BUILD.bazel",
            "packages/daemon/internal/launcher/memoryguard_live_test.go")},
        "activation_boundary": "The original public target declares no LIVE opt-in or inherited LIVE variable; ordinary config=ci forwards no LIVE variable. Exact source guards bind those input declarations.",
    }
    save(root / "ordinary-live-inputs.json", observed)
    require(observed["client_live_opt_in_absent"], "The ordinary wrapper client unexpectedly activates whole-machine live guards")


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
    (root / "targets.txt").write_text("\n".join(TARGETS) + "\n", encoding="utf-8")
    (root / "prebuild-targets.txt").write_text("\n".join(PREBUILD) + "\n", encoding="utf-8")
    save(root / "wrapper-declarations.json", DECLARATIONS)
    save(root / "nested-required-cases.json", list(NESTED_CASES))
    save(root / "known-original-skips.json", {
        "cases": KNOWN_SKIP_REASONS, "environment_gate": "LEGION_MEMORY_GUARD_LIVE=1",
        "classification": "Only these source-matching LIVE-unset gate skips are not executed in the ordinary target configuration; raw skipped outcomes remain unchanged.",
        "decision": ORDINARY_SCOPE_DECISION, "current_shards": None,
    })
    save(root / "bun-required-cases.json", BUN_CASES)
    save(root / "support-labels.json", {"service_labels": sorted(SERVICES)})
    with Path(os.environ["GITHUB_ENV"]).open("a") as environment:
        environment.write(f"TESTED_SHA={SOURCE}\nLEGION_BASE_SHA={BASE}\n")
    (root / "setup-log.sh").write_text(
        'if [[ "${I7439_SETUP_LOG_ACTIVE:-}" != 1 ]]; then\n'
        '  export I7439_SETUP_LOG_ACTIVE=1\n'
        '  exec > >(tee -a "${PROOF_DIR:?}/setup-bazel.log") 2>&1\n'
        'fi\n', encoding="utf-8")
    print(f"Checked source {SOURCE}, tree {TREE}, sole parent of observed workflow {head}.")
    print("The unchanged launcher selection retains two opt-in live cases as not executed in the ordinary configuration, never live-body passes.")


def comparison(root, workspace):
    declarations = runpy.run_path(str(workspace / "bazel/stage-change-base.py"))["declarations"](workspace / "MODULE.bazel")
    snapshots = []
    for name, declaration in declarations.items():
        path = root / "change-base" / (name + ".tar")
        with tarfile.open(path) as archive:
            manifest = json.load(archive.extractfile("snapshot.json"))
        require(manifest == {"commit": BASE, **declaration}, f"Wrong comparison-base snapshot: {name}")
        snapshots.append({"repository": name, "path": path.relative_to(root).as_posix(),
                          "sha256": digest(path), "manifest": manifest})
    save(root / "comparison-base-trace.json", {
        "source_sha": SOURCE, "comparison_base": BASE,
        "source_reference_trace_sha256": digest(root / "comparison-base-source-trace.txt"),
        "snapshots": snapshots,
        "boundary": "All MODULE change_base snapshots are staged once before repository resolution. The pinned source-reference trace is retained; no unconfigured dependency query or case execution is inferred from it.",
    })
    print(f"Retained comparison-base trace and {len(snapshots)} staged snapshots.")


def memory_mounts():
    text = Path("/proc/self/mountinfo").read_text()
    mounts = []
    for name in ("/mnt/legion-bazel-sandbox", "/dev/shm"):
        matches = [line.split() for line in text.splitlines() if len(line.split()) > 6 and line.split()[4] == name]
        require(matches, f"No original tmpfs mount at {name}")
        fields = matches[-1]
        values = os.statvfs(name)
        mounts.append({
            "path": name, "mountinfo": " ".join(fields), "type": fields[fields.index("-") + 1],
            "options": fields[5].split(","), "bytes": values.f_blocks * values.f_frsize,
            "available_bytes": values.f_bavail * values.f_frsize,
            "writable_executable": os.access(name, os.W_OK | os.X_OK),
        })
    return mounts


def resources(root, workspace):
    guard(root, workspace, "after-setup")
    shutil.copyfile(Path.home() / ".bazelrc", root / "setup.bazelrc")
    require("LEGION_MEMORY_GUARD_LIVE" not in os.environ,
            "The ordinary wrapper route must not activate whole-machine live memory guards")
    require(os.environ.get("CI") == os.environ.get("GITHUB_ACTIONS") == "true",
            "CI=true and GITHUB_ACTIONS=true must reach the unchanged original wrappers")
    require(os.environ.get("RUNNER_OS") == "Linux" and os.environ.get("RUNNER_ARCH") == "X64",
            "The original wrappers require native Linux x86_64")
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
    mounts = memory_mounts()
    sandbox, shared = mounts
    source_profile = workspace / "packages/dispatch/e2e/browser-profiles.ts"
    require("const FIREFOX_PROFILE_NEED = 4 * 64 * 2 ** 20;" in source_profile.read_text(),
            "The original Firefox profile shared-memory budget changed")
    budget_ok = (cpus >= MINIMUM_CPUS and memory_mb * 2 ** 20 > FIREFOX_PROFILE_BYTES
                 and all(row["type"] == "tmpfs" and "rw" in row["options"]
                         and 0 < row["bytes"] < memory for row in mounts)
                 and "noexec" not in shared["options"] and shared["writable_executable"]
                 and shared["available_bytes"] >= FIREFOX_PROFILE_BYTES
                 and sandbox["bytes"] + FIREFOX_PROFILE_BYTES < memory)
    sysctls = {}
    for name in ("/proc/sys/kernel/apparmor_restrict_unprivileged_userns", "/proc/sys/user/max_user_namespaces"):
        path = Path(name)
        if path.is_file():
            sysctls[name] = path.read_text().strip()
    save(root / "runner-resources.json", {
        "runner_os": os.environ["RUNNER_OS"], "runner_arch": os.environ["RUNNER_ARCH"],
        "runner_name": os.environ.get("RUNNER_NAME"), "cpu_affinity": affinity, "cgroup_limits": limits,
        "available_memory_bytes": memory, "bazel_jobs": cpus, "bazel_cpu": cpus,
        "bazel_memory_mb": memory_mb, "memory_fraction": "1/2", "local_test_jobs": 1,
        "minimum_cpu_reservation": MINIMUM_CPUS, "memory_mounts": mounts,
        "firefox_profile_need_bytes": FIREFOX_PROFILE_BYTES,
        "browser_profile_source_sha256": digest(source_profile),
        "ci_environment": {"CI": os.environ["CI"], "GITHUB_ACTIONS": os.environ["GITHUB_ACTIONS"]},
        "sysctls": sysctls, "budget_satisfies_reservations": budget_ok,
        "boundary": "Observed affinity/cgroup and mount budgets only. Tmpfs pages and browser shared memory consume this memory, not extra RAM. No peak-memory, runtime or nested-namespace capability claim.",
    })
    require(budget_ok, "Observed CPU, cgroup memory, original sandbox tmpfs or executable /dev/shm cannot satisfy the unchanged browser budgets")
    with Path(os.environ["GITHUB_ENV"]).open("a") as environment:
        environment.write(f"BAZEL_CPUS={cpus}\nBAZEL_MEMORY_MB={memory_mb}\n")
    print(f"Observed budget: {cpus} CPU(s), {memory_mb} MiB for Bazel; largest CPU tag {MINIMUM_CPUS}; one test at a time; Firefox profile need {FIREFOX_PROFILE_BYTES} bytes inside the measured shared tmpfs.")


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
        for target in TARGETS:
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
    for current in (("prebuild",) if phase == "prebuild" else ("test",)):
        bep = root / current / "bep.json"
        if not bep.is_file():
            bep = root / current / "build.json"
        if not bep.is_file():
            errors.append(f"Missing {current} BEP")
            continue
        with bep.open(encoding="utf-8") as stream:
            for number, line in enumerate(stream, 1):
                try:
                    event = json.loads(line)
                    configured_id = event.get("id", {}).get("targetConfigured")
                    if configured_id:
                        configured.append({"phase": current, "label": label(configured_id.get("label", "")),
                                           "identity": configured_id, "configured": event.get("configured", {})})
                    completed_id = event.get("id", {}).get("targetCompleted")
                    if completed_id:
                        completed.append({"phase": current, "label": label(completed_id.get("label", "")),
                                          "identity": completed_id, "completed": event.get("completed", {})})
                    summary_id = event.get("id", {}).get("testSummary")
                    if summary_id:
                        summaries.append({"phase": current, "label": label(summary_id.get("label", "")),
                                          "identity": summary_id, "summary": event.get("testSummary", {})})
                    action = event.get("action", {})
                    if action and (action.get("stdout") or action.get("stderr") or action.get("success") is False):
                        owner = event.get("id", {}).get("actionCompleted", {}).get("label") or action.get("label", "")
                        actions.append({"phase": current, "label": label(owner), "id": event.get("id"), "action": action})
                        for name in ("stdout", "stderr"):
                            uri = action.get(name, {}).get("uri")
                            if not uri:
                                continue
                            try:
                                location = urlsplit(uri)
                                require(location.scheme == "file" and not location.netloc,
                                        f"Expected a local action log, received {uri!r}")
                                path = Path(unquote(location.path))
                                row = copy_once(path, root / current / "action-logs" / hashlib.sha256(uri.encode()).hexdigest() / name)
                                outputs.append({**row, "phase": current, "label": label(owner), "uri": uri, "name": name})
                            except (OSError, ValueError) as error:
                                errors.append(f"{current} {label(owner)} {name}: {error}")
                    result_id = event.get("id", {}).get("testResult")
                    if not result_id:
                        continue
                    target = label(result_id.get("label", ""))
                    results.append({"phase": current, "label": target, "identity": result_id,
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
                        outputs.append({**row, "phase": current, "label": target, "identity": result_id,
                                        "uri": uri, "name": output.get("name")})
                        if output.get("name") == "test.xml":
                            require(uri not in xml_index or xml_index[uri] == row["path"], "Ambiguous XML URI")
                            xml_index[uri] = row["path"]
                except (OSError, ValueError, TypeError, AttributeError) as error:
                    errors.append(f"{current} BEP line {number}: {error}")
    if phase == "prebuild":
        save(root / "prebuild-collection.json", {
            "errors": errors, "outputs": outputs, "manifest": list(copied.values()),
            "actions": actions, "configured": configured, "completed": completed,
            "results": results, "summaries": summaries,
        })
        (root / "prebuild/collection.exit").write_text(str(int(bool(errors))) + "\n")
        for error in errors:
            print(error, file=sys.stderr)
        print(f"Immediately retained {len(copied)} available action logs and {len(actions)} action events; no producer count is asserted.")
        return int(bool(errors))
    (root / "test").mkdir(exist_ok=True)
    save(root / "test/test-xml-index.json", {uri: str(Path(path).relative_to("test")) for uri, path in xml_index.items()})
    save(root / "collected-outputs.json", outputs)
    save(root / "artifact-manifest.json", sorted(copied.values(), key=lambda row: row["path"]))
    save(root / "action-events.json", actions)
    save(root / "configured-test-targets.json", configured)
    save(root / "completed-targets.json", completed)
    save(root / "raw-test-results.json", results)
    save(root / "raw-test-summaries.json", summaries)
    try:
        guard(root, workspace, "after-test")
        save(root / "memory-mounts-after-test.json", memory_mounts())
        ordinary_live_inputs(root, workspace)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        errors.append(str(error))
    save(root / "collection-errors.json", errors)
    for error in errors:
        print(error, file=sys.stderr)
    print(f"Retained {len(copied)} raw files and {len(outputs)} advertised outputs from {len(TARGETS)} exact testlog directories.")
    return int(bool(errors))


def undeclared(directory):
    files = {}
    for output in directory.rglob("test.outputs"):
        if not output.is_dir():
            continue
        for path in output.rglob("*"):
            if not path.is_file() or path.name == "outputs.zip":
                continue
            name = path.relative_to(output).as_posix()
            require(name not in files, f"Repeated raw undeclared output {name}")
            files[name] = (path, None)
    for path in directory.rglob("outputs.zip"):
        with zipfile.ZipFile(path) as archive:
            names = archive.namelist()
            require(len(names) == len(set(names)), "Repeated undeclared-output ZIP member")
            for name in names:
                member = PurePosixPath(name)
                require(not member.is_absolute() and ".." not in member.parts, "An undeclared ZIP member leaves its output directory")
                if name.endswith("/"):
                    continue
                key = member.as_posix()
                if key in files:
                    raw, zipped = files[key]
                    require(zipped is None and raw.read_bytes() == archive.read(name), "The ZIP and raw undeclared output differ")
                else:
                    files[key] = (path, name)
    return files


def output_bytes(files, name):
    require(name in files, f"Missing original undeclared output: {name}")
    path, member = files[name]
    if member is None:
        return path.read_bytes()
    with zipfile.ZipFile(path) as archive:
        return archive.read(member)


def original_tools(root):
    directory = Path((root / "bin-path").read_text().strip()) / "packages/pi-legion/bun_test_judge_docker.runfiles"
    mappings = [line.split(",") for line in (directory / "_repo_mapping").read_text().splitlines()]
    repositories = {parts[2] for parts in mappings if len(parts) == 3 and parts[1] == "bun" and parts[0] in ("", "_main")}
    require(len(repositories) == 1, "The original wrapper has no unique Bun runfile repository mapping")
    bun = directory / next(iter(repositories)) / "bun"
    checkers = [path for path in (directory / "_main/bazel/casecap").rglob("check")
                if path.is_file() and os.access(path, os.X_OK)]
    require(bun.is_file() and os.access(bun, os.X_OK) and len(checkers) == 1,
            "Original built Bun/checker runfiles are unavailable; no replacement tool or parser qualifies")
    save(root / "native-reader-tools.json", {
        "bun": {"path": str(bun), "sha256": digest(bun)},
        "casecap": {"path": str(checkers[0]), "sha256": digest(checkers[0])},
    })
    return bun, checkers[0]


def native_report(root, workspace, bun, target, kind, path):
    environment = dict(os.environ, I7439_WORKSPACE=str(workspace), I7439_KIND=kind, I7439_REPORT=str(path))
    result = subprocess.run([str(bun), "--eval", NATIVE_READER], cwd=workspace, env=environment,
                            capture_output=True, check=False)
    destination = root / "native-readers" / target[2:].replace(":", "/")
    destination.mkdir(parents=True, exist_ok=True)
    (destination / "reader.stdout").write_bytes(result.stdout)
    (destination / "reader.stderr").write_bytes(result.stderr)
    (destination / "reader.exit").write_text(str(result.returncode) + "\n")
    require(result.returncode == 0, f"The repository's original {kind} reader failed for {target}")
    return json.loads(result.stdout)


def check_caps(root, workspace, checker, target, kind, records, caps):
    command = [str(checker), "--runner", kind, "--target", target, "--caps", str(caps), "--records", str(records)]
    if kind == "bun":
        command += ["--bun-directory", "packages/pi-legion"]
    result = subprocess.run(command, cwd=workspace, capture_output=True, check=False)
    destination = root / "native-readers" / target[2:].replace(":", "/")
    destination.mkdir(parents=True, exist_ok=True)
    (destination / "casecap.stdout").write_bytes(result.stdout)
    (destination / "casecap.stderr").write_bytes(result.stderr)
    (destination / "casecap.exit").write_text(str(result.returncode) + "\n")
    require(result.returncode == 0, f"The original {kind} case-cap checker refused {target}")


def go_report(root, workspace, checker, target, tree, reports, files):
    index = DECLARATIONS[target]["shard_index"]
    declared_data = output_bytes(files, "declared-tests.txt")
    shard_data = output_bytes(files, "shard-tests.txt")
    declared, selected = declared_data.decode().splitlines(), shard_data.decode().splitlines()
    require(declared and selected and len(declared) == len(set(declared)) and len(selected) == len(set(selected))
            and set(selected) <= set(declared), f"{target} has missing, repeated or inconsistent original shard inventories")
    require({node.get("name", "").split("/", 1)[0] for node in tree.iter("testcase")} == set(selected),
            f"{target} XML does not equal its original wrapper's shard list")
    destination = root / "native-readers" / target[2:].replace(":", "/")
    destination.mkdir(parents=True, exist_ok=True)
    declared_path, shard_path = destination / "declared-tests.txt", destination / "shard-tests.txt"
    declared_path.write_bytes(declared_data)
    shard_path.write_bytes(shard_data)
    required = destination / "required-cases.json"
    save(required, {LAUNCHER: [case for case in declared if case not in KNOWN_SKIP_CASES]})
    environment = dict(os.environ, GO_TEST_WRAP_TESTV="1", TEST_TARGET=target, XML_OUTPUT_FILE=str(reports["test.xml"]),
                       GO_TEST_DECLARED_TESTS=str(declared_path), GO_TEST_SHARD_TESTS=str(shard_path),
                       TEST_SHARD_INDEX=str(index), TEST_TOTAL_SHARDS="8")
    result = subprocess.run([
        "bash", str(workspace / "bazel/go/required-cases-check.sh"), "--name", "i7439-userns-wrappers",
        "--cases", str(required), "--", str(reports["test.log"]), "-test.paniconexit0",
    ], cwd=workspace, env=environment, capture_output=True, check=False)
    (destination / "required-cases.stdout").write_bytes(result.stdout)
    (destination / "required-cases.stderr").write_bytes(result.stderr)
    (destination / "required-cases.exit").write_text(str(result.returncode) + "\n")
    require(result.returncode == 0, f"The original required-case/shard checker refused {target}")
    names = [name for name in files if PurePosixPath(name).parent.as_posix() == "casecap"
             and PurePosixPath(name).match("go-*.jsonl")]
    require(len(names) == 1, f"{target} lacks one original public-wrapper Go completion record")
    data = output_bytes(files, names[0])
    rows = [json.loads(line) for line in data.decode().splitlines()]
    require(rows and rows[-1] == {"complete": True}, f"{target} has no original complete Go frame footer")
    seen = set()
    skipped = {node.get("name") for node in tree.iter("testcase") if node.find("skipped") is not None}
    for row in rows[:-1]:
        require(isinstance(row, dict) and {"case", "status", "seconds"} <= row.keys()
                and row.keys() <= {"case", "status", "seconds", "wait"}, f"Malformed original Go frame: {target}")
        case = row["case"]
        require(case in selected and case not in seen
                and row["status"] == ("skip" if case in skipped else "pass"),
                f"{target} has a missing, duplicate, unexpected or inconsistent original Go case outcome")
        seen.add(case)
    require(seen == set(selected), f"{target} original Go frames omit selected top-level cases")
    record_path = destination / "go-record.jsonl"
    record_path.write_bytes(data)
    caps = workspace / DECLARATIONS[target]["case_caps"]
    check_caps(root, workspace, checker, target, "go", record_path, caps)
    skipped = {node.get("name"): next(iter(node.findall("skipped"))) for node in tree.iter("testcase")
               if node.find("skipped") is not None}
    return {"kind": "rules_go-shard", "cases": selected, "declared": declared, "shard_index": index, "shards": 8,
            "case_record": names[0], "case_caps": str(caps.relative_to(workspace)),
            "case_caps_sha256": digest(caps), "nested_cases": sorted(set(selected) & set(NESTED_CASES)),
            "not_executed": [{"case": name, "status": "skip", "reason": KNOWN_SKIP_REASONS[name],
                              "xml_skip": dict(node.attrib), "xml_text": node.text}
                             for name, node in sorted(skipped.items())]}


def bun_report(root, workspace, bun, checker, target, tree, reports):
    require(tree.tag == "testsuites" and tree.get("name") == "bun test", "The judge wrapper has no native Bun JUnit report")
    cases = native_report(root, workspace, bun, target, "bun-junit", reports["test.xml"])
    identities = []
    for case in cases:
        file = PurePosixPath("packages/pi-legion") / case.get("file", "")
        identity = [file.as_posix(), *case.get("suites", [])[1:], case.get("name")]
        require(case.get("status") == "passed", "A native Bun judge case was skipped or failed")
        identities.append(identity)
    require(len(identities) == len(BUN_CASES) and {tuple(value) for value in identities} == {tuple(value) for value in BUN_CASES},
            "The native Bun judge JUnit report omits, repeats or changes an original case identity")
    check_caps(root, workspace, checker, target, "bun", reports["test.xml"], "default")
    return {"kind": "bun-junit", "cases": identities, "case_cap_seconds": 60,
            "nested_evidence": "Original judge-omp assertions compare mount namespaces and Bubblewrap's isolated read/write view; no Docker daemon is substituted."}


def browser_report(root, workspace, bun, target, tree, reports, files):
    project = BROWSER_TARGETS[target][0]
    destination = root / "native-readers" / target[2:].replace(":", "/")
    destination.mkdir(parents=True, exist_ok=True)
    report_path = destination / "playwright-report.json"
    report_path.write_bytes(output_bytes(files, "playwright-report.json"))
    report = native_report(root, workspace, bun, target, "playwright", report_path)
    rows = report["rows"]
    stats = report["stats"]
    require(rows and not report["errors"] and stats.get("expected") == len(rows)
            and all(stats.get(name) == 0 for name in ("skipped", "unexpected", "flaky")),
            f"{target} has incomplete, skipped, failed, flaky or empty native Playwright reports")
    identities, specs = set(), set()
    for row in rows:
        require(row.get("identity") not in identities, f"{target} repeats a native Playwright row")
        identities.add(row["identity"])
        parts, results = row["parts"], row["results"]
        require(parts["project"] == project and PurePosixPath(parts["spec"]).name in BROWSER_SPECS[project],
                f"{target} changed its original project or spec selection")
        specs.add(PurePosixPath(parts["spec"]).name)
        require(row["status"] == "expected" and len(results) == 1 and results[0].get("retry") == 0
                and results[0].get("status") == "passed" and not results[0].get("errors")
                and type(results[0].get("duration")) in (int, float) and results[0]["duration"] >= 0,
                f"{target} has a missing, retried, skipped or unsuccessful native Playwright row")
    require(specs == BROWSER_SPECS[project], f"{target} omitted an original selected browser spec")
    xml_cases = list(tree.iter("testcase"))
    require(len(xml_cases) == len(rows) and all(node.get("classname") for node in xml_cases),
            f"{target} XML is not its complete native Playwright case report")
    text = reports["test.log"].read_text(errors="replace")
    for name in ("hosts", "resolv.conf"):
        expected = digest(workspace / "packages/dispatch/e2e" / ("name-files." + name))
        require(f"name-files.sh: /etc/{name} holds sha256 {expected}" in text,
                f"{target} lacks its original nested user/mount namespace bind verification for /etc/{name}")
    if project != "chromium":
        count = output_bytes(files, f"rows/alone-{project}.txt").decode().strip()
        require(count.isdecimal() and int(count) == len(rows), f"{target} original runner row count disagrees with its native reports")
        blob = output_bytes(files, f"blob-report/report-alone-{project}.zip")
        require(blob[:2] == b"PK", f"{target} has no original Playwright blob report")
    if project == "firefox-alone":
        require("so Firefox's profile stays in" not in text, "The original Firefox profile fell back from its required shared-memory budget")
    return {"kind": "playwright", "cases": sorted(identities), "project": project,
            "specs": sorted(specs), "source_test_timeout_ms": 60000,
            "native_retries": "original configuration retained; any observed retry is unqualified",
            "selection_boundary": "Unchanged original project/filter plus native reporter row counts and identities; no synthetic shell case or independent static TypeScript registration census."}


def qualify(root, workspace):
    save(root / "qualification-status.json", {"qualified": False, "reason": "Qualification incomplete; unexpected skips, skipped named proofs, failures, missing reports, interruptions and timeouts are unqualified."})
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
    require(os.environ.get("CI") == os.environ.get("GITHUB_ACTIONS") == "true", "The original CI prerequisite-failure behavior was weakened")
    require("LEGION_MEMORY_GUARD_LIVE" not in os.environ, "The ordinary route unexpectedly activates whole-machine live guards")
    live_inputs = load(root / "ordinary-live-inputs.json")
    require(live_inputs.get("client_live_opt_in_absent") is True and live_inputs.get("source_sha") == SOURCE
            and all(digest(workspace / name) == value for name, value in live_inputs.get("source_files", {}).items())
            and set(live_inputs.get("source_files", {})) == {
                ".bazelrc", "packages/daemon/internal/launcher/BUILD.bazel",
                "packages/daemon/internal/launcher/memoryguard_live_test.go"},
            "Missing or changed evidence of original LIVE-unset configured inputs")
    require(load(root / "wrapper-declarations.json") == DECLARATIONS, "The original wrapper declarations changed")
    require(load(root / "nested-required-cases.json") == list(NESTED_CASES), "The nested operation assertions changed")
    require(load(root / "bun-required-cases.json") == BUN_CASES, "The original Bun identities changed")
    require(load(root / "support-labels.json") == {"service_labels": sorted(SERVICES)}, "The original PostgreSQL service declaration changed")
    require((root / "targets.txt").read_text().splitlines() == TARGETS, "The exact 14-label selection changed")
    require((root / "prebuild-targets.txt").read_text().splitlines() == PREBUILD, "The single complete prebuild target list changed")
    require((Path.home() / ".bazelrc").read_bytes() == (root / "setup.bazelrc").read_bytes(), "The original installed sandbox configuration changed")
    resources_data = load(root / "runner-resources.json")
    require(resources_data.get("budget_satisfies_reservations") is True
            and resources_data.get("bazel_cpu", 0) >= MINIMUM_CPUS and resources_data.get("local_test_jobs") == 1
            and resources_data.get("minimum_cpu_reservation") == MINIMUM_CPUS
            and resources_data.get("firefox_profile_need_bytes") == FIREFOX_PROFILE_BYTES
            and resources_data.get("ci_environment") == {"CI": "true", "GITHUB_ACTIONS": "true"}
            and resources_data.get("browser_profile_source_sha256") == digest(workspace / "packages/dispatch/e2e/browser-profiles.ts"),
            "Observed resources do not satisfy original CPU/shared-memory declarations")
    memory = resources_data["available_memory_bytes"]
    require(resources_data["bazel_memory_mb"] == memory // (2 * 1024 * 1024)
            and resources_data["bazel_memory_mb"] * 2 ** 20 > FIREFOX_PROFILE_BYTES,
            "The original half-memory budget changed or cannot hold browser shared memory")
    mounts = resources_data["memory_mounts"]
    require([row["path"] for row in mounts] == ["/mnt/legion-bazel-sandbox", "/dev/shm"]
            and all(row["type"] == "tmpfs" and "rw" in row["options"] and 0 < row["bytes"] < memory for row in mounts)
            and "noexec" not in mounts[1]["options"] and mounts[1]["writable_executable"]
            and mounts[1]["available_bytes"] >= FIREFOX_PROFILE_BYTES
            and mounts[0]["bytes"] + FIREFOX_PROFILE_BYTES < memory, "Original browser tmpfs/shared-memory budget is unavailable")
    require(load(root / "collection-errors.json") == [], "Raw artifact collection recorded errors")
    require((root / "comparison-base.exit").read_text().strip() == "0", "Comparison-base staging or tracing failed")
    base_trace = load(root / "comparison-base-trace.json")
    require(base_trace.get("source_sha") == SOURCE and base_trace.get("comparison_base") == BASE
            and base_trace.get("source_reference_trace_sha256") == digest(root / "comparison-base-source-trace.txt"),
            "The comparison-base trace changed")
    for snapshot in base_trace["snapshots"]:
        require(digest(root / snapshot["path"]) == snapshot["sha256"] and snapshot["manifest"]["commit"] == BASE,
                "A staged comparison-base snapshot changed")
    for name in ("collection.exit", "result-reader-tee.exit", "collection-tee.exit"):
        require((root / "prebuild" / name).read_text().strip() == "0", "Immediate prebuild retention failed")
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
        require(record_data.get("head_sha") == SOURCE == os.environ["TESTED_SHA"] and record_data.get("base_sha") == BASE,
                f"Wrong {phase} source")
        require(record_data.get("command") == command and record_data.get("termination") == "exited"
                and record_data.get("exit_code") == 0 and record_data.get("event_file") == "complete",
                f"{phase} did not finish with a complete successful BEP; timeout or interruption is unqualified")
        require(not record_data.get("failed_targets") and not record_data.get("unjudged_targets"), f"{phase} has failed or unjudged targets")
        for path in (out / "phase.exit", out / "process.exit", out / "log-tee.exit", out / "result-reader.exit",
                     out / f"bazel-state/{command}.exit"):
            require(path.read_text().strip() == "0", f"Nonzero independent exit: {path}")
        for path in (out / "bazel.log", out / f"{command}-exec.binpb.zst"):
            require(path.is_file() and path.stat().st_size > 0, f"Missing full process or execution log: {path}")
        records[phase] = record_data
    completed = load(root / "completed-targets.json")
    for target in PREBUILD:
        rows = [row for row in completed if row["phase"] == "prebuild" and row["label"] == target and not row["identity"].get("aspect")]
        require(len(rows) == 1 and rows[0]["completed"].get("success") is True
                and rows[0]["identity"].get("configuration", {}).get("id"), f"Missing unique successful configured prebuild target: {target}")
    configured = load(root / "configured-test-targets.json")
    for target, declaration in DECLARATIONS.items():
        for phase in ("prebuild", "test"):
            rows = [row for row in configured if row["phase"] == phase and row["label"] == target]
            require(len(rows) == 1, f"Missing unique {phase} configuration: {target}")
            require(set(rows[0]["configured"].get("tag", [])) == set(declaration["tags"])
                    and rows[0]["configured"].get("testSize") == declaration["size"].upper(),
                    f"Original {phase} tags, CPU reservations or size changed: {target}")
    raw_results = load(root / "raw-test-results.json")
    require(len(raw_results) == len(TARGETS) and {row["label"] for row in raw_results} == set(TARGETS)
            and all(row["phase"] == "test" for row in raw_results), "Expected one original test execution per selected public label")
    for row in raw_results:
        result, coordinate = row["result"], row["identity"]
        require(tuple(coordinate.get(key) for key in ("run", "shard", "attempt")) == (1, 1, 1)
                and coordinate.get("configuration", {}).get("id") and result.get("status") == "PASSED"
                and not result.get("cachedLocally") and not result.get("executionInfo", {}).get("cachedRemotely")
                and result.get("executionInfo", {}).get("strategy") == "linux-sandbox"
                and result.get("executionInfo", {}).get("exitCode", 0) == 0,
                f"{row['label']} has no uncached first passing linux-sandbox attempt")
    raw_summaries = load(root / "raw-test-summaries.json")
    require(len(raw_summaries) == len(TARGETS) and {row["label"] for row in raw_summaries} == set(TARGETS)
            and all(row["phase"] == "test" and row["summary"].get("overallStatus") == "PASSED"
                    and not row["summary"].get("totalNumCached") for row in raw_summaries),
            "The native BEP has missing, repeated, cached, failing or flaky summaries")
    summaries, attempts = records["test"].get("test_summaries", []), records["test"].get("test_attempts", [])
    require(records["test"].get("tests_judged") == len(TARGETS) and len(summaries) == len(attempts) == len(TARGETS)
            and {row.get("label") for row in summaries} == {row.get("label") for row in attempts} == set(TARGETS)
            and all(row.get("status") == "PASSED" for row in summaries), "Not every original label was judged once and passed")
    outputs, manifest = load(root / "collected-outputs.json"), load(root / "artifact-manifest.json")
    manifest_paths = {row["path"] for row in manifest}
    require(len(manifest_paths) == len(manifest) and all(row["path"] in manifest_paths for row in outputs),
            "An advertised raw artifact has no unique manifest entry")
    for row in manifest:
        require(digest(root / row["path"]) == row["sha256"], f"Retained raw artifact changed: {row['path']}")
    sys.dont_write_bytecode = True
    specification = importlib.util.spec_from_file_location("checked_ci_failed_targets", workspace / ".github/scripts/ci-failed-targets.py")
    reader = importlib.util.module_from_spec(specification)
    sys.modules[specification.name] = reader
    specification.loader.exec_module(reader)
    bun, checker = original_tools(root)
    qualified, go_rows = [], []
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
        require((root / "test" / attempt["xml_path"]).resolve() == xml.resolve(), "The original reader indexed another XML report")
        with xml.open("rb") as report:
            tree = reader.ET.parse(report, parser=reader.ET.XMLParser(target=reader.ReportTree())).getroot()
        xml_cases = list(tree.iter("testcase"))
        require(xml_cases, f"{target} has no original child cases")
        skipped = []
        for node in xml_cases:
            signals = [child for child in node if child.tag in reader.CASE_TAGS]
            if not signals:
                continue
            name = node.get("name", "")
            expected = KNOWN_SKIP_REASONS.get(name)
            require(target in GO_TARGETS and expected is not None and len(signals) == 1 and signals[0].tag == "skipped",
                    f"{target} has an unexpected skipped, failing, errored or flaky XML case")
            message = signals[0].get("message", "")
            body = signals[0].text or ""
            output = node.find("system-out")
            output_text = "" if output is None else "".join(output.itertext())
            reason_lines = body.splitlines() + output_text.splitlines()
            require(expected in (message, body.strip()) or any(line.strip().endswith(expected) for line in reason_lines),
                    f"{target} live-case skip does not carry its exact original LIVE-unset gate reason")
            skipped.append(name)
        require(len(skipped) < len(xml_cases), f"{target} ran no case outside its opt-in skips")
        require(not all(node.get("name") == target[2:].replace(":", "/") and node.get("file") is None for node in xml_cases),
                f"{target} has synthetic shell XML rather than original child-case evidence")
        directory = root / "test/testlogs" / target[2:].replace(":", "/")
        files = undeclared(directory)
        if target in GO_TARGETS:
            native = go_report(root, workspace, checker, target, tree, reports, files)
            go_rows.append(native)
        elif target == BUN_TARGET:
            native = bun_report(root, workspace, bun, checker, target, tree, reports)
        else:
            native = browser_report(root, workspace, bun, target, tree, reports, files)
        qualified.append({"label": target, **native, "run": 1, "shard": 1, "attempt": 1, "cached": False,
                          "xml": xml.relative_to(root).as_posix(), "declaration": DECLARATIONS[target],
                          "raw_classification": "passed-with-xml-skips" if skipped else "passed",
                          "unconditional_all_passed": not skipped,
                          "ordinary_target_classification": "original-configured-target-obligation",
                          "scope_decision": ORDINARY_SCOPE_DECISION if skipped else None})
    require(len(go_rows) == 8 and len({tuple(row["declared"]) for row in go_rows}) == 1,
            "Original launcher shards disagree about the declared binary cases")
    dealt = [case for row in go_rows for case in row["cases"]]
    require(len(dealt) == len(set(dealt)) and set(dealt) == set(go_rows[0]["declared"]),
            "The eight original launcher shards do not execute each declared case exactly once")
    require(set(NESTED_CASES) <= set(dealt), "Original nested user/PID/mount/network or child/shard evidence is missing")
    guard(root, workspace, "after-proof")
    require((Path.home() / ".bazelrc").read_bytes() == (root / "setup.bazelrc").read_bytes(),
            "The installed original sandbox configuration changed before qualification success")
    save(root / "qualified-proof.json", {
        **identity, "run_id": run_id, "labels": qualified, "service_labels": sorted(SERVICES),
        "unconditional_all_passed": not any(row.get("not_executed") for row in qualified),
        "raw_classification": "passed-with-xml-skips" if any(row.get("not_executed") for row in qualified) else "passed",
        "comparison_base_trace": base_trace, "nested_required_cases": NESTED_CASES,
        "known_original_env_gated_cases": KNOWN_SKIP_CASES,
        "evidence_boundary": "Only these 14 unchanged original wrappers at the pinned first parent on this hosted run. No producer, full-gate or PR-head claim. Original result and native Go/Bun/Playwright readers/checkers are reused. Native launcher inventories establish current partition; cap provenance is not shard mapping. Required nested user/PID/mount/network and named assertions must pass without skips. Exactly the two source-matching LIVE-unset opt-in cases may remain not executed in the ordinary configured-target result; raw skipped records are preserved and are never live-body or unconditional passes. No whole-machine guard activation occurs. Browser tmpfs/shared memory is part of observed memory, not extra RAM. Any timeout is unqualified.",
    })
    not_executed = [row for target in qualified for row in target.get("not_executed", [])]
    save(root / "qualification-status.json", {"qualified": True, "ordinary_configured_targets": len(qualified),
                                             "unconditional_all_passed": not not_executed,
                                             "not_executed": not_executed, "services": len(SERVICES),
                                             "scope_decision": ORDINARY_SCOPE_DECISION})
    print(f"Qualified {len(qualified)} ordinary configured-target outcomes; {len(not_executed)} opt-in live cases remain NOT EXECUTED and retain raw skipped outcomes.")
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
