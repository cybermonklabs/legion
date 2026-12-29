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
CI_ARTIFACT, PART_ARTIFACT = "bazel-bep", "bazel-bep-${{ matrix.part }}"
# The ci job's limit pays for three things: the steps before the build, the build itself, and the
# steps after it. The build gets what the other two do not need, so that no part of the job's limit
# goes unspent.
# PRE_BUILD_MINUTES: job start to the build's start was 678 s at the 99th percentile over the 7,048
# ci jobs of 2026-12-28 and 2026-12-29 (events.ci_job_steps_public), so 12 minutes holds it.
# POST_BUILD_MINUTES: the limits the steps after the build declare (4 + 2 + 2) and two minutes for
# the upload of the records, which declares none.
# BUDGET_MARGIN_SECONDS: the watchdog stops Bazel this far before the step's own limit, so that the
# step still prints which phase ran out and keeps the records that phase wrote.
PRE_BUILD_MINUTES = 12
POST_BUILD_MINUTES = 10
BUDGET_MARGIN_SECONDS = 10
BUDGET = re.compile(r"\bci_bazel_prepare ([0-9]+)\b")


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


def budget_problems(job_timeout, steps):
    giving = [step for step in steps if BUDGET.search(str(step.get("run") or ""))]
    if not giving:
        return []
    if len(giving) > 1:
        return [f"{CI}: {len(giving)} steps of job ci give Bazel a build budget, not 1"]
    step = giving[0]
    budgets = BUDGET.findall(str(step.get("run")))
    if len(budgets) > 1:
        return [f"{CI}: step {label(step)} gives Bazel {len(budgets)} build budgets, not 1"]
    step_timeout = step.get("timeout-minutes")
    want_step = job_timeout - PRE_BUILD_MINUTES - POST_BUILD_MINUTES
    found = []
    if step_timeout != want_step:
        found.append(
            f"{CI}: step {label(step)} has timeout-minutes {step_timeout}, and the job's {job_timeout}"
            f" less {PRE_BUILD_MINUTES} before the build and {POST_BUILD_MINUTES} after it leaves {want_step}")
        step_timeout = want_step
    want_budget = step_timeout * 60 - BUDGET_MARGIN_SECONDS
    if int(budgets[0]) != want_budget:
        found.append(
            f"{CI}: step {label(step)} gives Bazel {budgets[0]} s, and a {step_timeout} minute step"
            f" less the {BUDGET_MARGIN_SECONDS} s the watchdog keeps leaves {want_budget}")
    return found


ci_timeout, ci = shared(CI, "ci", {OWN_BASE})
problems = budget_problems(ci_timeout, ci)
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
