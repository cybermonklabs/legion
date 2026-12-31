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
MAIN_CACHE_JOBS = {
    "select": {OWN_BASE, "Divide the selection into parts", "Keep the selection for the parts"},
    "main-cache": {"Fetch the run's selection", "Take this part of the selection"},
}
SETUP_BAZEL = "./.github/actions/setup-bazel"
# The ci job starts without the shared repository cache. A part restores it before its build starts,
# so that the build's time limit does not hold the downloads of the whole graph's repositories.
# This one input may differ; every other setting of the step must still match.
CI_ONLY_SETUP_INPUT = ("restore-repository-cache", "false")
# Each part uploads its own Bazel records, and a run holds one artifact of a name.
CI_ARTIFACT, PART_ARTIFACT = "bazel-bep${{ env.LEGION_REPORT_SUFFIX }}", "bazel-bep-${{ matrix.part }}"
TAILNET_SECRET = "BUILD_SERVICE_TAILNET"
READ_STEP, JOIN_STEP = "Read the build service's private network", "Join the build service's private network"
TAILNET_STEPS = {READ_STEP, JOIN_STEP}
TAILNET_GATE = "[[ -z $BUILD_SERVICE ]] || "
SECRET_READ = re.compile(r"secrets\.BUILD_SERVICE(?![A-Za-z0-9_])", re.IGNORECASE)
BASE_GATE = "env.LEGION_BASE_SIGNS_IN != 'false'"
FREE_DISK_STEP = "Free disk space"
FORK_FLAG = "LEGION_FORK_PR"
FORK_EVENT = "${{ github.event_name == 'pull_request' && github.event.pull_request.head.repo.full_name != github.repository }}"
FORK_ROUTE = "env.LEGION_FORK_PR == 'true'"
HOST_ROUTE = "env.LEGION_FORK_PR != 'true'"


def host_steps(settings, steps):
    flag = settings.get("env", {}).get(FORK_FLAG)
    fork_steps = [step for step in steps if step.get("id", "").startswith("fork-")]
    if flag is None and not fork_steps:
        return steps
    if flag != FORK_EVENT or not fork_steps:
        sys.exit(f"::error::{CI}: the fork route needs the platform repository identity and its own steps")
    shared = []
    for step in steps:
        if set(step) == {"wait"} or step.get("name") == FREE_DISK_STEP:
            shared.append(step)
            continue
        condition = step.get("if", "")
        if step.get("name") == OWN_BASE and condition != HOST_ROUTE:
            sys.exit(f"::error::{CI}: {label(step)} has no host route guard")
        if step in fork_steps:
            if condition not in (FORK_ROUTE, f"always() && {FORK_ROUTE}"):
                sys.exit(f"::error::{CI}: {label(step)} can run outside the fork route")
            continue
        remainder = {key: value for key, value in step.items() if key != "if"}
        wrapped = condition.startswith("${{ ") and condition.endswith(" }}")
        expression = condition[4:-3] if wrapped else condition
        if expression != HOST_ROUTE:
            prefix = f"{HOST_ROUTE} && ("
            if not expression.startswith(prefix) or not expression.endswith(")"):
                sys.exit(f"::error::{CI}: {label(step)} has no host route guard")
            value = expression[len(prefix):-1]
            remainder["if"] = "${{ " + value + " }}" if wrapped else value
        shared.append(remainder)
    return shared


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
    return timeout, host_steps(settings, found) if path == CI and job == "ci" else found


def label(step):
    return step.get("name") or step.get("uses") or str(step.get("run") or step)[:60]


def shared(path, job, own):
    timeout, listed = job_settings(path, job)
    names = [step.get("name") for step in listed]
    for name in own:
        if names.count(name) != 1:
            sys.exit(f"::error::{path}: job {job} has {names.count(name)} steps named {name!r}, not 1")
    return timeout, [step for step in listed if step.get("name") not in own]


def permits_ci_cache_skip(ci_step, cache_step):
    if ci_step.get("uses") != SETUP_BAZEL:
        return False
    name, value = CI_ONLY_SETUP_INPUT
    inputs = ci_step.get("with")
    if not isinstance(inputs, dict) or inputs.get(name) != value:
        return False
    shared_inputs = {key: setting for key, setting in inputs.items() if key != name}
    return {**ci_step, "with": shared_inputs} == cache_step


def mirrors(ci_step, cache_step):
    inputs = ci_step.get("with")
    if isinstance(inputs, dict) and inputs.get("name") == CI_ARTIFACT:
        return {**ci_step, "with": {**inputs, "name": PART_ARTIFACT}} == cache_step
    return ci_step == cache_step or permits_ci_cache_skip(ci_step, cache_step)


ci_timeout, ci = shared(CI, "ci", {OWN_BASE})
problems = []
mirrored = set()
for job, own in MAIN_CACHE_JOBS.items():
    timeout, steps = shared(MAIN_CACHE, job, own)
    if job == "main-cache" and timeout != ci_timeout:
        problems.append(f"job timeout-minutes differs between {CI} ({ci_timeout}) and {MAIN_CACHE} ({timeout})")
    last = -1
    for step in steps:
        found = next((index for index, ci_step in enumerate(ci) if mirrors(ci_step, step)), None)
        if found is None:
            problems.append(f"{MAIN_CACHE}: job {job}'s step {label(step)} equals no step of {CI}")
        elif found <= last:
            problems.append(f"{MAIN_CACHE}: job {job} runs {label(step)} after {label(ci[last])}, and {CI} before it")
        else:
            last = found
            mirrored.add(found)
problems += [
    f"{CI}'s step {label(step)} is in no job of {MAIN_CACHE}"
    for index, step in enumerate(ci)
    if index not in mirrored
]
for path in (CI, MAIN_CACHE):
    doc = yaml.safe_load((root / path).read_text())
    for job, settings in doc["jobs"].items():
        for step in settings.get("steps") or []:
            if TAILNET_SECRET in str(step).upper() and step.get("name") not in TAILNET_STEPS:
                problems.append(f"{path}: job {job}'s step {label(step)} names {TAILNET_SECRET}, which Bazel would publish")
            if step.get("name") == READ_STEP and not str(step.get("run") or "").startswith(TAILNET_GATE):
                problems.append(f"{path}: job {job}'s step {label(step)} runs without the BUILD_SERVICE gate, so a run that cannot sign in would join the private network")
            env = step.get("env") or {}
            for value in env.values() if isinstance(env, dict) else [env]:
                if SECRET_READ.search(str(value)) and BASE_GATE not in str(value) and step.get("name") != FREE_DISK_STEP:
                    problems.append(f"{path}: job {job}'s step {label(step)} reads BUILD_SERVICE without {BASE_GATE}, so a comparison base that cannot sign in would get it")
        if TAILNET_SECRET in str({key: value for key, value in settings.items() if key != "steps"}).upper():
            problems.append(f"{path}: job {job} names {TAILNET_SECRET} outside its steps, which Bazel would publish")
    if TAILNET_SECRET in str({key: value for key, value in doc.items() if key != "jobs"}).upper():
        problems.append(f"{path}: the workflow names {TAILNET_SECRET} outside its jobs, which Bazel would publish")
if problems:
    for problem in problems:
        print(f"::error::{problem}")
    sys.exit(f"{MAIN_CACHE}'s jobs must match {CI}'s timeout and hold its ci steps")
print(f"{MAIN_CACHE} matches {CI}'s job timeout ({ci_timeout}), and its jobs hold {CI}'s {len(ci)} shared steps")
PY
