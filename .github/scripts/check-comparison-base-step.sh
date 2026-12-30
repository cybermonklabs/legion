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
#
# ## What it is for, and what it is not
#
# It catches an honest mistake: a name a writer forgot to put in `env:`, which is what #13945
# was. It is not a defence against an author who wants to hide an unbound read, and three review
# rounds settled that it should not try to become one.
#
# EVERY limit named below has a case in check-comparison-base-step.probe.sh, and nothing is
# claimed here that the probe does not test. An earlier revision stated two limits that did not
# exist - ShellCheck reports `${!NAME}` and `$((NAME + 0))`, so neither was a way past - and then
# stated a third that was wrong in detail: `$((TMPDIR + 0))` does get past, while
# `$((EDITOR + 0))` and `$((PAGER + 0))` are reported. Three wrong claims in three revisions is
# why a claim here now needs a test rather than a reading.
#
#   - A name ShellCheck treats as a shell's own environment that SHELL_ASSUMED does not list,
#     such as `$DISPLAY`.
#   - `$((TMPDIR + 0))`: ASSUMED_READ looks for `$NAME` and `${NAME}`, and arithmetic needs
#     neither. Only the SHELL_ASSUMED names ShellCheck itself ignores get past this way.
#   - An `env:` on the job or the workflow rather than the step. This check reads the step's own
#     `env:` only, so a name set there and read here is reported as missing. That is a false
#     report rather than a miss, and neither copy of the step relies on one today.
#
# The first two cost the writer a deliberate act with no reason behind it. The fault this exists
# to stop costs a writer nothing and happened once already.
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

# Set by the runner for EVERY event, so the script may read them with nothing in `env:`. Only the
# names the Actions documentation lists belong here, and only the ones every event sets: a name
# this tuple holds that the runner does not set is a hole, since the preamble then tells
# ShellCheck the step has a value it will not have. `TMPDIR` was such a name, and so were
# `GITHUB_BASE_REF` and `GITHUB_HEAD_REF`, which the documentation sets for a `pull_request`
# event only -- this step also runs on the merge bot's push, where a read of either fails under
# `set -u`. A reviewer found each of the three. Neither copy of the step reads them.
# https://docs.github.com/en/actions/reference/variables-reference
PROVIDED = (
    "CI", "GITHUB_ACTION", "GITHUB_ACTIONS", "GITHUB_ACTOR", "GITHUB_API_URL",
    "GITHUB_ENV", "GITHUB_EVENT_NAME", "GITHUB_EVENT_PATH", "GITHUB_JOB",
    "GITHUB_OUTPUT", "GITHUB_PATH", "GITHUB_REF", "GITHUB_REF_NAME", "GITHUB_REPOSITORY",
    "GITHUB_RUN_ATTEMPT", "GITHUB_RUN_ID", "GITHUB_RUN_NUMBER", "GITHUB_SERVER_URL", "GITHUB_SHA",
    "GITHUB_STEP_SUMMARY", "GITHUB_WORKSPACE", "HOME", "PATH", "RUNNER_ARCH", "RUNNER_OS",
    "RUNNER_TEMP", "RUNNER_TOOL_CACHE",
)
# A `${{ }}` substitution is refused outright rather than read. GitHub resolves it before the
# shell sees the script, so its result can be any text at all: `${{ '$X' }}` produces `$X` and
# makes a read this check cannot see, which is the same hole that lets an expression inject a
# command. Neither copy of this step needs one.
EXPRESSION = re.compile(r"\$\{\{")
# A ShellCheck directive inside the step would silence the check that is the whole point of this.
# It is matched anywhere, not only at the start of a line: `:; # shellcheck disable=SC2154` after
# a command silences the next line just as well, and an earlier revision missed exactly that.
DIRECTIVE = re.compile(r"#\s*shellcheck\b", re.IGNORECASE)
# ShellCheck never reports SC2154 for the names it treats as a shell's own environment, so
# removing one from PROVIDED does not make it visible: a step reading `$TMPDIR` passes ShellCheck
# whatever this file says. A reviewer found that with TMPDIR, which Actions does not document.
# These are therefore refused by name. The runner may happen to set some of them; a step that
# relies on one is relying on something no Actions documentation promises, and the documented
# name (`RUNNER_TEMP` for a temporary directory) is the one to read.
SHELL_ASSUMED = (
    "TMPDIR", "USER", "LOGNAME", "SHELL", "TERM", "LANG", "LC_ALL", "HOSTNAME", "OLDPWD",
    "EDITOR", "PAGER", "MAIL", "SHLVL", "UID", "EUID", "PPID", "RANDOM", "SECONDS", "COLUMNS",
)
ASSUMED_READ = re.compile(r"\$\{?#?(" + "|".join(SHELL_ASSUMED) + r")\b")

shellcheck = os.environ["SHELLCHECK"]
problems = []
read_steps = {}
# Exit 2 means this check could not read what it was asked to read, and exit 1 means it read it
# and found something. They were both 1 until a reviewer deleted a fixture and watched every
# probe case stay green: a missing file raised FileNotFoundError, the shell saw exit 1, and the
# case that expects a refusal accepted it. A check whose failure to see looks like a finding
# cannot be tested.
UNREADABLE = 2
for name in FILES:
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
        # An empty file parses to None, and `None.get` is a traceback whose exit status is 1,
        # which a case expecting a refusal accepts. A reviewer emptied a fixture and watched
        # every probe case stay green on it.
        print(f"::error::{name}: holds no YAML mapping, so this check read no workflow from it")
        sys.exit(UNREADABLE)
    read_steps[name] = 0
    jobs = doc.get("jobs") or {}
    for job_name, job in jobs.items():
        if name == FILES[0] and job_name == 'package-part' and 'ci' in jobs:
            if not job.get('steps') or job['steps'] is not jobs['ci'].get('steps'):
                problems.append(f"{name}: package-part must use the same steps as ci")
            else:
                continue
        for step in job.get("steps") or ():
            if not isinstance(step, dict) or step.get("name") != STEP:
                continue
            read_steps[name] += 1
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
                # SHELLCHECK_OPTS from the environment can change what ShellCheck reports and
                # how: `--format=quiet` makes it exit 1 with nothing on either stream, which
                # this check read as a clean run. The instrument takes its options from here.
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
            # EVERY finding is a problem, not only SC2154. A script ShellCheck cannot parse
            # reports SC1072 and SC1073 and no SC2154 at all, so filtering by code let an
            # unparseable step read as clean.
            reported = 0
            for line in found.stdout.splitlines():
                said = line.split(":", 3)[-1].strip() if line.count(":") >= 3 else line.strip()
                problems.append(f"{where}: {said}")
                reported += 1
            # A non-zero exit with nothing read is this check failing to see, not the step
            # passing. Say so rather than printing the clean message.
            if found.returncode != 0 and reported == 0:
                problems.append(
                    f"{where}: shellcheck exited {found.returncode} and this check read no "
                    f"finding from it, so it cannot say whether the step is sound"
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
