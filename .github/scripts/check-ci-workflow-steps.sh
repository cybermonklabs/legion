#!/usr/bin/env bash
set -euo pipefail

PYTHONDONTWRITEBYTECODE=1 python3 - "${1:-.}" <<'PY'
import re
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
# A changed lint program selects its own label and not the packages it checks, so the build step lints
# every package where the selection names the label that this file gives.
LINT_REPOSITORY = "bazel/go/lint_repository.bzl"
BUILD = "Build and test"
LINT_PASS = (
    """grep -qxE '//\\.\\.\\.|(@@?)?{}' "$selected" || match=$?\nif [[ $match == 1 ]]; then validate=true later=; fi\n""",
    """\nif [[ $validate == false ]]; then\n""",
    """\n  ci_lint_every_package "$status" "${{bazel_flags[@]}}" || status=$?\nfi\nexit "$status"\n""",
)
# An edit of a go.mod or go.sum reaches the targets that use its modules only where both bazel-diff
# captures name the repository that holds them. A repository left out would select too little, and no
# error would say so.
SELECT = "Select affected targets with bazel-diff"
MODULE = "MODULE.bazel"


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


def declared_proxies():
    try:
        texts = [(root / MODULE).read_text()]
        for package, name in re.findall(r'^include\("//([^:"]*):([^"]+)"\)', texts[0], re.M):
            texts.append((root / package / name).read_text())
    except OSError as error:
        sys.exit(f"::error::{MODULE}: cannot read the module proxies it declares: {error}")
    calls = re.findall(r"^go_module_proxy_repository\((.*?)\)$", "\n".join(texts), re.M | re.S)
    names = re.findall(r'\bname = "([^"]+)"', "\n".join(calls))
    if not names or len(names) != len(calls):
        sys.exit(f"::error::{MODULE} gives {len(names)} names for {len(calls)} go_module_proxy_repository calls")
    return sorted("@" + name for name in names)


def names_proxies(run, proxies):
    options = re.findall(r"^ *proxies=--fineGrainedHashExternalRepos=(\S+)$", run, re.M)
    captures = re.findall(r"^ *bazel-diff generate-hashes (.*)$", run.replace("\\\n", " "), re.M)
    return (
        [sorted(option.split(",")) for option in options] == [proxies]
        and len(captures) == 2
        and all('"$proxies"' in capture.split() for capture in captures)
    )


ci_timeout, ci = shared(CI, "ci", {OWN_BASE})
cache_timeout, main_cache = shared(MAIN_CACHE, "main-cache", {OWN_BASE, SAVE})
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
try:
    lint_programs = re.findall(r'\bprogram = Label\("(//[^"]+)"\)', (root / LINT_REPOSITORY).read_text())
except OSError as error:
    sys.exit(f"::error::{LINT_REPOSITORY}: cannot read the lint program's label: {error!r}")
if len(lint_programs) != 1:
    sys.exit(f"::error::{LINT_REPOSITORY} gives {len(lint_programs)} labels, not the lint program's one")
runs = [str(step.get("run")) for step in ci if step.get("name") == BUILD]
if len(runs) != 1 or not all(part.format(lint_programs[0]) in runs[0] for part in LINT_PASS):
    problems.append(f"{CI}'s step {BUILD} does not lint every package where the selection names {lint_programs[0]}")
proxies = declared_proxies()
if not names_proxies("\n".join(str(step.get("run")) for step in ci if step.get("name") == SELECT), proxies):
    problems.append(f"{CI}'s step {SELECT} does not name exactly {','.join(proxies)} in both captures")
if problems:
    for problem in problems:
        print(f"::error::{problem}")
    sys.exit(f"{MAIN_CACHE}'s main-cache job must match {CI}'s timeout and shared ci steps")
print(f"{MAIN_CACHE} matches {CI}'s job timeout ({ci_timeout}) and its {len(ci)} shared ci steps,")
print(f"plus its own {OWN_BASE!r} and {SAVE!r}")
PY
