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


ci_timeout, ci = shared(CI, "ci", {OWN_BASE})
cache_timeout, main_cache = shared(MAIN_CACHE, "main-cache", {OWN_BASE, SAVE})
problems = []
if ci_timeout != cache_timeout:
    problems.append(f"job timeout-minutes differs between {CI} ({ci_timeout}) and {MAIN_CACHE} ({cache_timeout})")
for index in range(max(len(ci), len(main_cache))):
    left = ci[index] if index < len(ci) else None
    right = main_cache[index] if index < len(main_cache) else None
    if left != right:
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
