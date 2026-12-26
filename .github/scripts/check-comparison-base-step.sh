#!/usr/bin/env bash
# The "Find the comparison base" step of ci.yaml and of main-cache.yaml reads no variable that
# nothing gives a value.
#
# ShellCheck's SC2154, "referenced but not assigned", is the check for that, and nothing in this
# repository runs it over a workflow step. //:workflow_lint runs ShellCheck through actionlint,
# and actionlint suppresses SC2154 for every `run:` script it passes on, because it cannot know
# which names the runner supplies. ShellCheck also skips capitalised names by default, under the
# same assumption, until `check-unassigned-uppercase` is enabled.
#
# So this check runs ShellCheck itself. It writes each copy of the step to a file under a preamble
# that declares exactly the names the step is entitled to -- its own `env:` keys and the names the
# runner sets -- and asks ShellCheck which remaining names are read without a value. The shell's
# own parser decides, so quoting, command substitution and one-command assignment prefixes are
# read the way bash reads them rather than the way a regular expression guesses.
#
# cybermonklabs/legion#13945 put such a read in ci.yaml, where this step is the fourth of every
# pull request's ci job: `$PR_BASE`, which no `env:` entry defined. The step runs under
# `set -euo pipefail`, so it stopped the step with "unbound variable" rather than giving a wrong
# answer, and every pull request's check went red until #14215 repaired it.
#
# The same change also wrote `PR_NUMBER` twice in that `env:` map. This check does NOT look for
# that: actionlint reports a duplicated key in an `env:` section, //:workflow_lint runs it, and
# that check fails on #13945's commit today.
#
# Why this step and not every step: the repository's steps pass names to each other by writing to
# $GITHUB_ENV, so a check over all of them has to read those writes before it can say a name is
# unset. This step is also the one place check-ci-workflow-steps.sh never reads, since that check
# compares ci.yaml's steps against main-cache.yaml's and excludes this step by name.
set -euo pipefail

SHELLCHECK=${SHELLCHECK:-$(command -v shellcheck)}
export SHELLCHECK
PYTHONDONTWRITEBYTECODE=1 python3 - "${1:-.}" <<'PY'
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

import yaml

root = Path(sys.argv[1])
STEP = "Find the comparison base"
FILES = (".github/workflows/ci.yaml", ".github/workflows/main-cache.yaml")

# Set by the runner for every step, so the script may read them with nothing in `env:`.
# https://docs.github.com/en/actions/reference/variables-reference
PROVIDED = (
    "CI", "GITHUB_ACTION", "GITHUB_ACTIONS", "GITHUB_ACTOR", "GITHUB_API_URL", "GITHUB_BASE_REF",
    "GITHUB_ENV", "GITHUB_EVENT_NAME", "GITHUB_EVENT_PATH", "GITHUB_HEAD_REF", "GITHUB_JOB",
    "GITHUB_OUTPUT", "GITHUB_PATH", "GITHUB_REF", "GITHUB_REF_NAME", "GITHUB_REPOSITORY",
    "GITHUB_RUN_ATTEMPT", "GITHUB_RUN_ID", "GITHUB_RUN_NUMBER", "GITHUB_SERVER_URL", "GITHUB_SHA",
    "GITHUB_STEP_SUMMARY", "GITHUB_WORKSPACE", "HOME", "PATH", "RUNNER_ARCH", "RUNNER_OS",
    "RUNNER_TEMP", "RUNNER_TOOL_CACHE", "TMPDIR",
)
# GitHub resolves `${{ ... }}` before the shell sees the script; a placeholder keeps the shell
# syntax around it intact.
EXPRESSION = re.compile(r"\$\{\{.*?\}\}", re.DOTALL)
FINDING = re.compile(r"^In .* line (\d+):$")

shellcheck = os.environ["SHELLCHECK"]
problems = []
read_steps = {}
for name in FILES:
    path = root / name
    try:
        doc = yaml.safe_load(path.read_text())
    except yaml.YAMLError as error:
        sys.exit(f"::error::{name}: cannot read: {error!r}")
    read_steps[name] = 0
    for job_name, job in (doc.get("jobs") or {}).items():
        for step in job.get("steps") or ():
            if not isinstance(step, dict) or step.get("name") != STEP:
                continue
            read_steps[name] += 1
            where = f"{name}: job {job_name}, {STEP!r}"
            script = step.get("run")
            if not isinstance(script, str) or not script.strip():
                problems.append(f"{where} has no run script to check")
                continue
            declared = list(step.get("env") or ()) + list(PROVIDED)
            preamble = "#!/usr/bin/env bash\n" + "".join(
                f'{given}="${{{given}:-}}"\n' for given in declared
            )
            with tempfile.TemporaryDirectory() as directory:
                written = Path(directory) / "step.sh"
                written.write_text(preamble + EXPRESSION.sub("placeholder", script))
                found = subprocess.run(
                    [
                        shellcheck, "--shell=bash", "--severity=warning",
                        "--enable=check-unassigned-uppercase", "--format=gcc", str(written),
                    ],
                    capture_output=True,
                    text=True,
                )
            for line in found.stdout.splitlines():
                if "SC2154" not in line:
                    continue
                said = line.split(" warning: ", 1)[-1].split(" [SC2154]")[0]
                problems.append(
                    f"{where}: {said}; its env does not set it and the runner does not supply "
                    f"it, and the step runs under `set -u`, so this stops it"
                )
            if found.returncode not in (0, 1):
                problems.append(f"{where}: shellcheck exited {found.returncode}: {found.stderr.strip()[:200]}")

# Each file must hold exactly one of these steps. Without this, renaming the step in one file
# leaves this check reading the other and reporting clean, which is the failure it exists to stop.
for name, found_steps in read_steps.items():
    if found_steps != 1:
        problems.append(
            f"{name} holds {found_steps} steps named {STEP!r}, not 1; this check read it {found_steps} times"
        )

if problems:
    for problem in problems:
        print(f"::error::{problem}")
    sys.exit(f"{len(problems)} problem(s) in the {STEP!r} step")
print(f"{sum(read_steps.values())} {STEP!r} steps: ShellCheck reports no name read without a value")
PY
