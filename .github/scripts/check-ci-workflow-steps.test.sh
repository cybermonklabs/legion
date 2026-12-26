#!/usr/bin/env bash
set -euo pipefail

PYTHONDONTWRITEBYTECODE=1 python3 - "${1:-.}" <<'PY'
import copy
from pathlib import Path
import subprocess
import sys
import tempfile

import yaml

root = Path(sys.argv[1]).resolve()
checker = root / ".github/scripts/check-ci-workflow-steps.sh"
ci = yaml.safe_load((root / ".github/workflows/ci.yaml").read_text())
main_cache = (root / ".github/workflows/main-cache.yaml").read_text()
BUILD = "Build and test"
RELEASE = "Release report disk reserve"


def steps(doc):
    return doc["jobs"]["ci"]["steps"]


def step(doc, name):
    return next(item for item in steps(doc) if item.get("name") == name)


def edit(name, before, after):
    def mutate(doc):
        item = step(doc, name)
        if before not in item["run"]:
            sys.exit(f"the case's text is no longer in {name!r}: {before}")
        item["run"] = item["run"].replace(before, after, 1)

    return mutate


def fields(name, **values):
    return lambda doc: step(doc, name).update({key.replace("_", "-"): value for key, value in values.items()})


def move_release_last(doc):
    release = step(doc, RELEASE)
    steps(doc).remove(release)
    steps(doc).append(release)


cases = [
    ("the workflows as they stand", lambda doc: None, 0),
    ("a longer test deadline", edit(BUILD, "--test_timeout=60,", "--test_timeout=61,"), 1),
    ("a changed build flag", edit(BUILD, "--jobs=64", "--jobs=63"), 1),
    ("other build targets", edit(BUILD, '"$patterns" --build_tag_filters', "//a:b --build_tag_filters"), 1),
    ("other test targets", edit(BUILD, '"$patterns" --build_tests_only', "//a:b --build_tests_only"), 1),
    ("an exit trap that hides a failure", edit(BUILD, "|| :' EXIT", "|| :; exit 0' EXIT"), 1),
    ("a longer build step", fields(BUILD, timeout_minutes=61), 1),
    ("a longer job", lambda doc: doc["jobs"]["ci"].update({"timeout-minutes": 101}), 1),
    ("a changed unrelated step", fields("Locate Bazel test reports", run="true"), 1),
    ("a larger reserve", edit("Free disk space", "256M", "512M"), 1),
    ("a census in the build step", edit(BUILD, "bazel build ", "df -i /\nbazel build "), 1),
    ("a census step elsewhere", lambda doc: steps(doc).append({"name": "Census", "run": "df -i /"}), 1),
    ("a conditional release", lambda doc: step(doc, RELEASE).update({"if": "success()"}), 1),
    ("a release after the reports", move_release_last, 1),
]
failed = False
with tempfile.TemporaryDirectory() as work:
    for number, (name, mutate, want) in enumerate(cases):
        doc = copy.deepcopy(ci)
        mutate(doc)
        tree = Path(work, str(number))
        workflows = tree / ".github/workflows"
        workflows.mkdir(parents=True)
        (workflows / "ci.yaml").write_text(yaml.safe_dump(doc, sort_keys=False))
        (workflows / "main-cache.yaml").write_text(main_cache)
        result = subprocess.run(["bash", str(checker), str(tree)], text=True, capture_output=True)
        refused = "::error::" in result.stderr + result.stdout and "Traceback" not in result.stderr
        passed = result.returncode == want and refused == (want == 1)
        failed |= not passed
        print(f"{'PASS' if passed else 'FAIL'} {name}: exit {result.returncode}, want {want}")
        if not passed:
            print(result.stdout + result.stderr)
sys.exit(failed)
PY
