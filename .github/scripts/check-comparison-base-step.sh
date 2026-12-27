#!/usr/bin/env bash
# Actionlint suppresses SC2154 because it cannot tell which variables the runner provides.
# Run ShellCheck on the comparison step directly. Steps that consume values written to
# GITHUB_ENV would also need a model of the preceding steps.
#
# This check reads only step-level env. ShellCheck assumes some variables are defined, such
# as DISPLAY. The explicit checks below catch some of those reads but not TMPDIR in arithmetic.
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
WORKFLOW = ".github/workflows/ci.yaml"

# A name must be available for both pull requests and staging pushes. For example,
# GITHUB_BASE_REF and GITHUB_HEAD_REF are pull-request-only.
# https://docs.github.com/en/actions/reference/variables-reference
PROVIDED = (
    "CI", "GITHUB_ACTION", "GITHUB_ACTIONS", "GITHUB_ACTOR", "GITHUB_API_URL",
    "GITHUB_ENV", "GITHUB_EVENT_NAME", "GITHUB_EVENT_PATH", "GITHUB_JOB",
    "GITHUB_OUTPUT", "GITHUB_PATH", "GITHUB_REF", "GITHUB_REF_NAME", "GITHUB_REPOSITORY",
    "GITHUB_RUN_ATTEMPT", "GITHUB_RUN_ID", "GITHUB_RUN_NUMBER", "GITHUB_SERVER_URL", "GITHUB_SHA",
    "GITHUB_STEP_SUMMARY", "GITHUB_WORKSPACE", "HOME", "PATH", "RUNNER_ARCH", "RUNNER_OS",
    "RUNNER_TEMP", "RUNNER_TOOL_CACHE",
)
# Actions expands these expressions before ShellCheck can see the resulting shell source.
EXPRESSION = re.compile(r"\$\{\{")
# A directive anywhere in the script can suppress ShellCheck findings.
DIRECTIVE = re.compile(r"#\s*shellcheck\b", re.IGNORECASE)
# ShellCheck treats these names as defined even when Actions does not supply them.
SHELL_ASSUMED = (
    "TMPDIR", "USER", "LOGNAME", "SHELL", "TERM", "LANG", "LC_ALL", "HOSTNAME", "OLDPWD",
    "EDITOR", "PAGER", "MAIL", "SHLVL", "UID", "EUID", "PPID", "RANDOM", "SECONDS", "COLUMNS",
)
ASSUMED_READ = re.compile(r"\$\{?#?(" + "|".join(SHELL_ASSUMED) + r")\b")

# Keep unreadable input distinct from a finding: a missing fixture must not pass a failure probe.
UNREADABLE = 2


def check_workflow(name):
    shellcheck = os.environ["SHELLCHECK"]
    problems = []
    read_steps = 0
    path = root / name
    try:
        text = path.read_text()
    except OSError as error:
        print(f"::error::{name}: cannot be read: {error}")
        sys.exit(UNREADABLE)
    try:
        doc = yaml.safe_load(text)
    except yaml.YAMLError as error:
        print(f"::error::{name}: is not readable YAML: {error}")
        sys.exit(UNREADABLE)
    if not isinstance(doc, dict):
        print(f"::error::{name}: holds no YAML mapping, so this check read no workflow from it")
        sys.exit(UNREADABLE)
    for job_name, job in (doc.get("jobs") or {}).items():
        for step in job.get("steps") or ():
            if not isinstance(step, dict) or step.get("name") != STEP:
                continue
            read_steps += 1
            where = f"{name}: job {job_name}, {STEP!r}"
            script = step.get("run")
            if not isinstance(script, str) or not script.strip():
                problems.append(f"{where} has no run script to check")
                continue
            if EXPRESSION.search(script):
                problems.append(
                    f"{where} holds a `${{{{ }}}}` substitution in its run script. Its result is "
                    f"text the shell parses and this check cannot read, so write what it needs "
                    f"into the step's `env:` and read it as a variable"
                )
                continue
            if DIRECTIVE.search(script):
                problems.append(
                    f"{where} holds a `# shellcheck` directive, which can silence the check this "
                    f"test exists to run; take it out"
                )
                continue
            for assumed in sorted({match for match in ASSUMED_READ.findall(script)}
                                  - set(step.get("env") or ())):
                problems.append(
                    f"{where} reads ${assumed}, which ShellCheck treats as always set and the "
                    f"Actions documentation does not promise; read the documented name instead, "
                    f"or set it in the step's `env:`"
                )
            declared = list(step.get("env") or ()) + list(PROVIDED)
            preamble = "#!/usr/bin/env bash\n" + "".join(
                f'{given}="${{{given}:-}}"\n' for given in declared
            )
            with tempfile.TemporaryDirectory() as directory:
                written = Path(directory) / "step.sh"
                written.write_text(preamble + script)
                # Inherited options can suppress or hide findings.
                environment = dict(os.environ)
                environment.pop("SHELLCHECK_OPTS", None)
                found = subprocess.run(
                    [
                        shellcheck, "--shell=bash", "--severity=warning",
                        "--enable=check-unassigned-uppercase", "--format=gcc", str(written),
                    ],
                    capture_output=True,
                    text=True,
                    env=environment,
                )
            # A syntax error can report no SC2154 at all.
            reported = 0
            for line in found.stdout.splitlines():
                said = line.split(":", 3)[-1].strip() if line.count(":") >= 3 else line.strip()
                problems.append(f"{where}: {said}")
                reported += 1
            # A failed invocation without findings cannot certify the script.
            if found.returncode != 0 and reported == 0:
                problems.append(
                    f"{where}: shellcheck exited {found.returncode} and this check read no "
                    f"finding from it, so it cannot say whether the step is sound"
                )
            if found.returncode not in (0, 1):
                problems.append(f"{where}: shellcheck exited {found.returncode}: {found.stderr.strip()[:200]}")

    if read_steps != 1:
        problems.append(f"{name} holds {read_steps} steps named {STEP!r}, not 1")
    return problems


problems = check_workflow(WORKFLOW)

if problems:
    for problem in problems:
        print(f"::error::{problem}")
    sys.exit(f"{len(problems)} problem(s) in the {STEP!r} step")
print(f"{WORKFLOW}: ShellCheck passed the {STEP!r} step")
PY
