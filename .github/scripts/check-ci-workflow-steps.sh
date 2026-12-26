#!/usr/bin/env bash
set -euo pipefail

PYTHONDONTWRITEBYTECODE=1 python3 - "${1:-.}" <<'PY'
import sys
from pathlib import Path

import yaml

root = Path(sys.argv[1])
CI = ".github/workflows/ci.yaml"
MAIN_CACHE = ".github/workflows/main-cache.yaml"
OWN_BASE = "Find the comparison base"
SAVE = "Save Bazel repository cache on main"
DOCKER_SETUP = "Start isolated test Docker"
BAZEL_SETUP = "./.github/actions/setup-bazel"
CI_ONLY_DOCKER_MOUNT = (
    "\n# with-tools.sh moves each requires-docker test into this cgroup to close its network,\n"
    "# and linux-sandbox mounts /sys read-only, so the test may write this one directory.\n"
    """net=$(sed -n 's/^LEGION_TEST_NET_CGROUP=//p' <<< "$settings")\n"""
    'echo "build --sandbox_writable_path=/sys/fs/cgroup'
    '${net:?test-docker.sh named no LEGION_TEST_NET_CGROUP}" >> "$HOME/.bazelrc"\n'
)


def job_settings(path, job):
    try:
        doc = yaml.safe_load((root / path).read_text())
        settings = doc["jobs"][job]
        timeout = settings["timeout-minutes"]
        found = settings["steps"]
    except (OSError, yaml.YAMLError, KeyError, TypeError) as error:
        sys.exit(f"::error::{path}: cannot read job {job}'s timeout-minutes and steps: {error!r}")
    if not isinstance(found, list) or not found:
        sys.exit(f"::error::{path}: job {job} lists no steps")
    return timeout, found


def label(step):
    return step.get("name") or step.get("uses") or str(step.get("run", ""))[:60]


def shared(path, job, own):
    timeout, listed = job_settings(path, job)
    names = [step.get("name") for step in listed]
    for name in own:
        if names.count(name) != 1:
            sys.exit(f"::error::{path}: job {job} has {names.count(name)} steps named {name!r}, not 1")
    return timeout, [step for step in listed if step.get("name") not in own]


def permits_ci_docker_mount(ci_step, cache_step):
    if ci_step is None or ci_step.get("name") != DOCKER_SETUP:
        return False
    run = ci_step.get("run")
    if not isinstance(run, str) or not run.endswith(CI_ONLY_DOCKER_MOUNT):
        return False
    shared_run = run.removesuffix(CI_ONLY_DOCKER_MOUNT) + "\n"
    return CI_ONLY_DOCKER_MOUNT not in shared_run and {**ci_step, "run": shared_run} == cache_step


def permits_ci_repository_cache(ci_step, cache_step):
    if not isinstance(ci_step, dict) or not isinstance(cache_step, dict):
        return False
    if ci_step.get("uses") != BAZEL_SETUP or cache_step.get("uses") != BAZEL_SETUP:
        return False
    ci_inputs, cache_inputs = ci_step.get("with"), cache_step.get("with")
    if not isinstance(ci_inputs, dict) or not isinstance(cache_inputs, dict):
        return False
    key = "restore-repository-cache"
    if ci_inputs.get(key) != "false" or key in cache_inputs:
        return False
    shared_inputs = {name: value for name, value in ci_inputs.items() if name != key}
    return {**ci_step, "with": shared_inputs} == cache_step


ci_timeout, ci = shared(CI, "ci", {OWN_BASE})
cache_timeout, main_cache = shared(MAIN_CACHE, "main-cache", {OWN_BASE, SAVE})
unique_docker_steps = all(
    sum(step.get("name") == DOCKER_SETUP for step in steps) == 1 for steps in (ci, main_cache)
)
unique_bazel_steps = all(
    sum(step.get("uses") == BAZEL_SETUP for step in steps) == 1 for steps in (ci, main_cache)
)
problems = []
if ci_timeout != cache_timeout:
    problems.append(f"job timeout-minutes differs between {CI} ({ci_timeout}) and {MAIN_CACHE} ({cache_timeout})")
for index in range(max(len(ci), len(main_cache))):
    left = ci[index] if index < len(ci) else None
    right = main_cache[index] if index < len(main_cache) else None
    bazel_setup = any(step is not None and step.get("uses") == BAZEL_SETUP for step in (left, right))
    if bazel_setup:
        matches = unique_bazel_steps and permits_ci_repository_cache(left, right)
    else:
        matches = left == right or (unique_docker_steps and permits_ci_docker_mount(left, right))
    if not matches:
        names = [label(step) if step else "no step" for step in (left, right)]
        if names[0] == names[1]:
            problems.append(f"shared step {index + 1}, {names[0]}, differs between {CI} and {MAIN_CACHE}")
        else:
            problems.append(f"shared step {index + 1} is {names[0]} in {CI} and {names[1]} in {MAIN_CACHE}")
if problems:
    for problem in problems:
        print(f"::error::{problem}")
    sys.exit(f"{MAIN_CACHE}'s main-cache job must match {CI}'s timeout and shared ci steps")
print(f"{MAIN_CACHE} matches {CI}'s job timeout ({ci_timeout}) and its {len(ci)} shared ci steps,")
print(f"plus its own {OWN_BASE!r} and {SAVE!r}")
PY
