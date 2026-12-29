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
CI_ARTIFACT, PART_ARTIFACT = "bazel-bep", "bazel-bep-${{ matrix.part }}"
HOSTED = "steps.ci-route.outputs.service == 'false'"
SERVICE = "steps.ci-route.outputs.service == 'true'"
SERVICE_STEPS = {
    "Check out the build service reporter",
    "Record the exact build service request",
    "Publish the build service request",
    "Await the build service verdict",
    "Publish the build service result",
}
DISK_GUARD = "if [[ '${{ steps.ci-route.outputs.service }}' == true ]]; then exit 0; fi\n"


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
    return step.get("name") or step.get("uses") or str(step.get("run") or step)[:60]


def hosted_ci_steps(steps):
    ids = [step.get("id") for step in steps]
    has_route = any(key in ids for key in ("ci-route", "service-verdict", "hosted-verdict", "require-verdict"))
    if has_route:
        for key in ("ci-route", "service-verdict", "hosted-verdict", "require-verdict"):
            if ids.count(key) != 1:
                sys.exit(f"::error::{CI}: the CI routes require one {key} step")
        if ids[0] != "ci-route" or ids[-1] != "require-verdict":
            sys.exit(f"::error::{CI}: select the route before work and check the verdict last")
        if {step.get("name") for step in steps if step.get("if") in (SERVICE, f"always() && {SERVICE}")} != SERVICE_STEPS:
            sys.exit(f"::error::{CI}: the build service route must guard exactly its own steps")
    for step in steps:
        condition = step.get("if", "")
        if step.get("id") in ("ci-route", "require-verdict") or condition in (SERVICE, f"always() && {SERVICE}"):
            continue
        step = dict(step)
        if step.get("id") == "hosted-verdict":
            del step["id"]
        if has_route and step.get("id") == "free-disk":
            if condition or not step.get("run", "").startswith(DISK_GUARD):
                sys.exit(f"::error::{CI}: the background disk step must start on both routes and exit early on the service route")
            step["run"] = step["run"].removeprefix(DISK_GUARD)
        elif has_route and "wait" in step:
            if condition:
                sys.exit(f"::error::{CI}: a background wait step cannot have a condition")
        elif condition == HOSTED:
            del step["if"]
        elif isinstance(condition, str) and condition.startswith(f"{HOSTED} && "):
            step["if"] = condition.removeprefix(f"{HOSTED} && ")
        elif isinstance(condition, str) and condition.startswith(f"always() && {HOSTED}"):
            step["if"] = condition.replace(f" && {HOSTED}", "", 1)
        elif has_route:
            sys.exit(f"::error::{CI}: {label(step)} needs the hosted CI route guard")
        yield step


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


ci_timeout, ci = job_settings(CI, "ci")
base_steps = sum(step.get("name") == OWN_BASE for step in ci)
if base_steps != 1:
    sys.exit(f"::error::{CI}: job ci has {base_steps} steps named {OWN_BASE!r}, not 1")
ci = [step for step in hosted_ci_steps(ci) if step.get("name") != OWN_BASE]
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
if problems:
    for problem in problems:
        print(f"::error::{problem}")
    sys.exit(f"{MAIN_CACHE}'s jobs must match {CI}'s timeout and hold its ci steps")
print(f"{MAIN_CACHE} matches {CI}'s job timeout ({ci_timeout}), and its jobs hold {CI}'s {len(ci)} shared steps")
PY
