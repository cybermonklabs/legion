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
# A changed lint program selects its own label and not the packages it checks, so the build step lints
# every package where the selection names the label that this file gives. For any other selection its
# build and its tests lint what they build.
LINT_REPOSITORY = "bazel/go/lint_repository.bzl"
BUILD = "Build and test"
LINT_PASS = (
    """grep -qxE '//\\.\\.\\.|(@@?)?{}' "$selected" || match=$?\nif [[ $match == 1 ]]; then validate=true later=; fi\nbuild_lints=$validate\nif grep -qxF '//...' "$selected"; then build_lints=true; fi\n""",
    """\nif [[ $validate == false ]]; then phases+=(lint); fi\nresult=0\nfor phase in "${{phases[@]}}"; do\n""",
    """\n  elif [[ $phase == lint ]]; then\n""",
    """\n    ci_lint_every_package "$result" "$build_lints" "${{bazel_flags[@]}}" || status=$?\n""",
    """\n  if [[ $result == 0 ]]; then result=$status; fi\n""",
    """\ndone\nexit "$result"\n""",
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
try:
    lint_programs = re.findall(r'\bprogram = Label\("(//[^"]+)"\)', (root / LINT_REPOSITORY).read_text())
except OSError as error:
    sys.exit(f"::error::{LINT_REPOSITORY}: cannot read the lint program's label: {error!r}")
if len(lint_programs) != 1:
    sys.exit(f"::error::{LINT_REPOSITORY} gives {len(lint_programs)} labels, not the lint program's one")
runs = [str(step.get("run")) for step in ci if step.get("name") == BUILD]
if (
    len(runs) != 1
    or not all(part.format(lint_programs[0]) in runs[0] for part in LINT_PASS)
    or runs[0].count("--run_validations") != 3
    or runs[0].count('"--run_validations=$validate"') != 2
    or runs[0].count('"--run_validations=$build_lints"') != 1
):
    problems.append(f"{CI}'s step {BUILD} does not lint every package where the selection names {lint_programs[0]}")
proxies = declared_proxies()
if not names_proxies("\n".join(str(step.get("run")) for step in ci if step.get("name") == SELECT), proxies):
    problems.append(f"{CI}'s step {SELECT} does not name exactly {','.join(proxies)} in both captures")
if problems:
    for problem in problems:
        print(f"::error::{problem}")
    sys.exit(f"{MAIN_CACHE}'s jobs must match {CI}'s timeout and hold its ci steps")
print(f"{MAIN_CACHE} matches {CI}'s job timeout ({ci_timeout}), and its jobs hold {CI}'s {len(ci)} shared steps")
PY
