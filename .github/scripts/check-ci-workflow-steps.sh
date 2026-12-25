#!/usr/bin/env bash
# main-cache.yaml's job runs ci.yaml's ci steps on each push to main. A YAML anchor cannot reach
# another file, so main-cache.yaml holds a copy. This check fails when the copy differs from ci.yaml
# in any step but the two that differ on purpose: "Find the comparison base", which reads each
# workflow's own events, and main-cache.yaml's "Save Bazel repository cache on main".
#
# Run from the repository root: .github/scripts/check-ci-workflow-steps.sh
# CI runs it as the Bazel test //:check_ci_workflow_steps.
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


def steps(path, job):
    try:
        doc = yaml.safe_load((root / path).read_text())
        found = doc["jobs"][job]["steps"]
    except (OSError, yaml.YAMLError, KeyError, TypeError) as error:
        sys.exit(f"::error::{path}: cannot read job {job}'s steps: {error!r}")
    if not isinstance(found, list) or not found:
        sys.exit(f"::error::{path}: job {job} lists no steps")
    return found


def label(step):
    return step.get("name") or step.get("uses") or str(step.get("run", ""))[:60]


def shared(path, job, own):
    listed = steps(path, job)
    names = [step.get("name") for step in listed]
    for name in own:
        if names.count(name) != 1:
            sys.exit(f"::error::{path}: job {job} has {names.count(name)} steps named {name!r}, not 1")
    return [step for step in listed if step.get("name") not in own]


ci = shared(CI, "ci", {OWN_BASE})
main_cache = shared(MAIN_CACHE, "main-cache", {OWN_BASE, SAVE})
problems = []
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
    sys.exit(f"{MAIN_CACHE}'s main-cache steps must equal {CI}'s ci steps but for {OWN_BASE!r} and {SAVE!r}")
print(f"{MAIN_CACHE} runs {CI}'s {len(ci)} shared ci steps, plus its own {OWN_BASE!r} and {SAVE!r}")
PY
