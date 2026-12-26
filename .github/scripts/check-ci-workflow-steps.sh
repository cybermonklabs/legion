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
# PR #14064 lets four wrapped Docker fixtures enter their network-restricted test cgroup
# under Bazel's read-only /sys. Only CI appends this exact writable-mount block.
CI_ONLY_DOCKER_MOUNT = (
    "\n# with-tools.sh moves each requires-docker test into this cgroup to close its network,\n"
    "# and linux-sandbox mounts /sys read-only, so the test may write this one directory.\n"
    """net=$(sed -n 's/^LEGION_TEST_NET_CGROUP=//p' <<< "$settings")\n"""
    'echo "build --sandbox_writable_path=/sys/fs/cgroup'
    '${net:?test-docker.sh named no LEGION_TEST_NET_CGROUP}" >> "$HOME/.bazelrc"\n'
)
SETUP_BAZEL = "./.github/actions/setup-bazel"
# PR #14239 starts the ci job without the shared repository cache, which it no longer reads.
# main-cache keeps restoring it, because its own successful run saves it. This one input may
# differ; every other setting of the step must still match.
CI_ONLY_SETUP_INPUT = ("restore-repository-cache", "false")
CI_REPORT_RESERVE = """if ! fallocate -l 256M -- "$RUNNER_TEMP/ci-report-disk-reserve"; then
  rm -f -- "$RUNNER_TEMP/ci-report-disk-reserve"
  echo '::warning::Could not reserve disk space for CI reports.'
fi
"""
CI_REPORT_EXIT = """trap 'rm -f -- "$RUNNER_TEMP/ci-report-disk-reserve" || :' EXIT
"""
CI_CENSUS = """census="$GITHUB_WORKSPACE/.github/scripts/ci-disk-census.sh"
if [[ ! -f "$census" ]]; then census="$PWD/.github/scripts/ci-disk-census.sh"; fi
bash "$census" %s || printf '%%s\\n' '::warning::%s disk census unavailable.'
"""
CI_RELEASE_STEP = {
    "name": "Release report disk reserve",
    "if": "always()",
    "working-directory": ".",
    "run": 'rm -f -- "$RUNNER_TEMP/ci-report-disk-reserve"',
}
CI_EXIT_CENSUS_STEP = {
    "name": "Report disk before Docker teardown",
    "if": "always()",
    "run": CI_CENSUS % ("exit-before-docker", "Post-build"),
}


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


def permits_ci_cache_skip(ci_step, cache_step):
    if ci_step is None or cache_step is None or ci_step.get("uses") != SETUP_BAZEL:
        return False
    name, value = CI_ONLY_SETUP_INPUT
    inputs = ci_step.get("with")
    if not isinstance(inputs, dict) or inputs.get(name) != value:
        return False
    shared_inputs = {key: setting for key, setting in inputs.items() if key != name}
    return {**ci_step, "with": shared_inputs} == cache_step


def diagnostic_steps(steps):
    steps = [dict(step) for step in steps]
    names = [step.get("name") for step in steps]
    additions = (
        ("Free disk space", CI_REPORT_RESERVE,
         "  /opt/hostedtoolcache/CodeQL\n", "df -h /\n"),
        ("Build and test", CI_REPORT_EXIT,
         "set -euo pipefail\n", 'if [[ -f "$GITHUB_WORKSPACE/.github/scripts/ci-build-and-test.sh" ]]; then\n'),
    )
    for name, block, before, after in additions:
        if names.count(name) != 1:
            sys.exit(f"::error::{CI}: expected exactly one {name!r} step")
        step = steps[names.index(name)]
        run = step.get("run", "")
        needle = before + block + after
        if run.count(block) != 1 or run.count(needle) != 1:
            sys.exit(f"::error::{CI}: unexpected diagnostics in {name!r}")
        step["run"] = run.replace(needle, before + after, 1)
    before_name = "Report free space before build"
    if names.count(before_name) != 1:
        sys.exit(f"::error::{CI}: expected exactly one {before_name!r} step")
    before_step = steps[names.index(before_name)]
    if before_step != {"name": before_name, "run": CI_CENSUS % ("before-build", "Pre-build")}:
        sys.exit(f"::error::{CI}: unexpected pre-build disk census")
    before_step["run"] = "df -h /"
    if names.count(CI_RELEASE_STEP["name"]) != 1 or names.count(CI_EXIT_CENSUS_STEP["name"]) != 1:
        sys.exit(f"::error::{CI}: expected exactly one reserve release and exit census")
    build = names.index("Build and test")
    if steps[build + 1:build + 3] != [CI_RELEASE_STEP, CI_EXIT_CENSUS_STEP] or names[build + 3:build + 4] != ["Stop isolated test Docker"]:
        sys.exit(f"::error::{CI}: reserve release and exit census must precede Docker teardown")
    del steps[build + 1:build + 3]
    return steps


ci_timeout, ci = shared(CI, "ci", {OWN_BASE})
cache_timeout, main_cache = shared(MAIN_CACHE, "main-cache", {OWN_BASE, SAVE})
ci = diagnostic_steps(ci)
unique_docker_steps = all(
    sum(step.get("name") == DOCKER_SETUP for step in steps) == 1 for steps in (ci, main_cache)
)
problems = []
if ci_timeout != cache_timeout:
    problems.append(f"job timeout-minutes differs between {CI} ({ci_timeout}) and {MAIN_CACHE} ({cache_timeout})")
for index in range(max(len(ci), len(main_cache))):
    left = ci[index] if index < len(ci) else None
    right = main_cache[index] if index < len(main_cache) else None
    permitted = (unique_docker_steps and permits_ci_docker_mount(left, right)) or permits_ci_cache_skip(left, right)
    if left != right and not permitted:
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
