#!/usr/bin/env bash
# The "Find the comparison base" step of ci.yaml and of main-cache.yaml reads only variables that
# have a value, and sets each of its `env:` keys once.
#
# This step is the one place check-ci-workflow-steps.sh never reads: that check compares the two
# files step by step and excludes this step by name, because each file's copy is its own. So a
# fault here passes every check in the repository and shows up as a red run.
#
# Both rules it holds were broken at once by cybermonklabs/legion#13945, in ci.yaml, where the
# step is the fourth of every pull request's ci job: a `PR_NUMBER` key written twice, of which
# YAML keeps only the last, and a read of `$PR_BASE`, which no `env:` entry defined. The step runs
# under `set -euo pipefail`, so the second one stops it with "unbound variable" rather than
# producing a wrong answer.
#
# It is deliberately narrow. A check over every step of every workflow would be better and is not
# this: the repository's steps pass names to each other through $GITHUB_ENV, and reading that
# correctly is its own piece of work.
set -euo pipefail

PYTHONDONTWRITEBYTECODE=1 python3 - "${1:-.}" <<'PY'
import re
import sys
from pathlib import Path

import yaml

root = Path(sys.argv[1])
STEP = "Find the comparison base"
FILES = (".github/workflows/ci.yaml", ".github/workflows/main-cache.yaml")

# Set by the runner for every step, so the script may read them with nothing in `env:`.
# https://docs.github.com/en/actions/reference/variables-reference
PROVIDED = {
    "CI", "GITHUB_ACTION", "GITHUB_ACTIONS", "GITHUB_ACTOR", "GITHUB_API_URL", "GITHUB_BASE_REF",
    "GITHUB_ENV", "GITHUB_EVENT_NAME", "GITHUB_EVENT_PATH", "GITHUB_HEAD_REF", "GITHUB_JOB",
    "GITHUB_OUTPUT", "GITHUB_PATH", "GITHUB_REF", "GITHUB_REF_NAME", "GITHUB_REPOSITORY",
    "GITHUB_RUN_ATTEMPT", "GITHUB_RUN_ID", "GITHUB_RUN_NUMBER", "GITHUB_SERVER_URL", "GITHUB_SHA",
    "GITHUB_STEP_SUMMARY", "GITHUB_WORKSPACE", "HOME", "IFS", "PATH", "PWD", "RUNNER_ARCH",
    "RUNNER_OS", "RUNNER_TEMP", "RUNNER_TOOL_CACHE", "TMPDIR",
}
# `$1`, `$@`, `$?` and the rest belong to the shell; `${...}` holding anything but a plain name is
# an expansion this check does not read.
NAME = re.compile(r"\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?")
ASSIGNED = re.compile(
    r"""(?:^|[;&|(]\s*|\b(?:then|do|else|elif|if|while|until)\s+|!\s*)\s*"""
    r"""(?:export\s+|local\s+|declare\s+(?:-\w+\s+)*|readonly\s+)?"""
    r"""([A-Za-z_][A-Za-z0-9_]*)=|"""
    r"""\bfor\s+([A-Za-z_][A-Za-z0-9_]*)\s+in\b|"""
    r"""\bread\s+(?:-\w+\s+|-\w+\s*\S+\s+)*([A-Za-z_][A-Za-z0-9_ ]*)|"""
    r"""\bmapfile\s+(?:-\w+\s+|-\w+\s*\S+\s+)*([A-Za-z_][A-Za-z0-9_]*)""",
    re.MULTILINE,
)
# `$name` inside single quotes is not a shell expansion: jq reads its own.
SINGLE_QUOTED = re.compile(r"'[^']*'", re.DOTALL)
EXPRESSION = re.compile(r"\$\{\{.*?\}\}", re.DOTALL)


def assigned(script):
    found = set()
    for match in ASSIGNED.finditer(script):
        for group in match.groups():
            if group:
                found.update(group.split())
    return found


def env_keys_in_file(lines, step_env):
    """The step's `env:` keys as the file lists them, so a repeat stays visible to this check.

    yaml.safe_load keeps the last of a repeated key and says nothing, which is why the duplicate
    has to be read from the file's own lines rather than from the parsed step.
    """
    wanted = set(step_env)
    for number, line in enumerate(lines):
        if line.strip() != "env:":
            continue
        indent, keys, end = None, [], number + 1
        while end < len(lines):
            if not lines[end].strip() or lines[end].lstrip().startswith("#"):
                end += 1
                continue
            key = re.match(r"(\s+)([A-Za-z_][A-Za-z0-9_-]*):", lines[end])
            if not key or (indent is not None and len(key.group(1)) != indent):
                break
            indent = len(key.group(1))
            keys.append(key.group(2))
            end += 1
        if keys and set(keys) == wanted:
            return keys
    return None


problems = []
read_steps = 0
for name in FILES:
    path = root / name
    text = path.read_text()
    try:
        doc = yaml.safe_load(text)
    except yaml.YAMLError as error:
        sys.exit(f"::error::{name}: cannot read: {error!r}")
    lines = text.splitlines()
    for job_name, job in (doc.get("jobs") or {}).items():
        for step in job.get("steps") or ():
            if not isinstance(step, dict) or step.get("name") != STEP:
                continue
            script = step.get("run")
            if not isinstance(script, str):
                problems.append(f"{name}: job {job_name}'s {STEP!r} step has no run script")
                continue
            read_steps += 1
            step_env = step.get("env") or {}
            where = f"{name}: job {job_name}, {STEP!r}"
            have = PROVIDED | set(step_env) | assigned(script)
            shell = SINGLE_QUOTED.sub("''", EXPRESSION.sub("", script))
            for missing in sorted(set(NAME.findall(shell)) - have):
                problems.append(
                    f"{where} reads ${missing}, which its env does not set and the script "
                    f"never assigns; the step runs under `set -u`, so this stops it"
                )
            keys = env_keys_in_file(lines, step_env)
            if keys is None:
                problems.append(f"{where}: could not find its env block in the file's own lines")
                continue
            for repeated in sorted({key for key in keys if keys.count(key) > 1}):
                problems.append(f"{where} sets env {repeated} more than once; YAML keeps only the last")

if not read_steps:
    sys.exit(f"::error::found no step named {STEP!r} in {', '.join(FILES)}; this check read nothing")
if problems:
    for problem in problems:
        print(f"::error::{problem}")
    sys.exit(f"{len(problems)} problem(s) in the {STEP!r} step")
print(f"{read_steps} {STEP!r} steps: every variable read has a value, and no env key repeats")
PY
