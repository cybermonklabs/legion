#!/usr/bin/env bash
# The src of each //.github/ci/jobs:<job>_steps target (bazel/sh/defs.bzl, job_steps_test): the
# files one job's own steps read (dispatch://INFRA-6699's plan, D21), which are the target's
# runfiles. It checks each of them:
# - an action (action.yml or action.yaml) parses as YAML, and each file it names from its own
#   directory ($GITHUB_ACTION_PATH/<path>, ${{ github.action_path }}/<path>) and each local action
#   its steps use (uses: ./<directory>) is in the runfiles, so the target declares it;
# - another YAML file parses;
# - a shell script (*.sh, or a file whose first line runs bash or sh) passes bash -n;
# - a Python script (*.py, or a file whose first line runs python3) compiles, written to a scratch
#   file of the test's own, so nothing is written beside the source.
# It prints one line a problem and fails when there is one, and prints how many files of each kind
# it checked.
set -euo pipefail

cd "$TEST_SRCDIR/_main"
exec python3 - <<'PY'
import os
import py_compile
import re
import subprocess
import sys
import tempfile

import yaml

OWN = re.compile(
    r"(?:\$\{\{\s*github\.action_path\s*\}\}|\$\{GITHUB_ACTION_PATH\}|\$GITHUB_ACTION_PATH\b)(/[A-Za-z0-9_.@%+/-]*)"
)
problems = []
counts = {"action": 0, "yaml": 0, "shell": 0, "python": 0}
scratch = tempfile.mkdtemp(dir=os.environ.get("TEST_TMPDIR"))


def first_line(path):
    with open(path, "rb") as handle:
        return handle.readline(200).decode(errors="replace")


def strings(value):
    """Every string a step's run:, with: and env: hold."""
    if isinstance(value, str):
        yield value
    elif isinstance(value, dict):
        for item in value.values():
            yield from strings(item)
    elif isinstance(value, list):
        for item in value:
            yield from strings(item)


def check_action(path, document):
    directory = os.path.dirname(path)
    steps = ((document or {}).get("runs") or {}).get("steps") or []
    for step in steps:
        if not isinstance(step, dict):
            continue
        uses = step.get("uses")
        if isinstance(uses, str) and uses.startswith("./"):
            used = uses[2:].rstrip("/")
            if not any(os.path.isfile(os.path.join(used, name)) for name in ("action.yml", "action.yaml")):
                problems.append(f"{path}: a step uses {uses}, whose action.yml is no file of this target")
        texts = [step.get("run")] + [text for key in ("with", "env") for text in strings(step.get(key))]
        for text in texts:
            if not isinstance(text, str):
                continue
            code = "\n".join(line for line in text.splitlines() if not line.lstrip().startswith("#"))
            for match in OWN.finditer(code):
                named = os.path.normpath(directory + match.group(1))
                if not os.path.exists(named):
                    problems.append(f"{path}: names {match.group(0)}, which is {named}, no file of this target")


for top, directories, files in os.walk(".", followlinks=True):
    directories.sort()
    for name in sorted(files):
        path = os.path.relpath(os.path.join(top, name))
        line = first_line(path)
        if name in ("action.yml", "action.yaml") or name.endswith((".yml", ".yaml")):
            action = name in ("action.yml", "action.yaml")
            try:
                with open(path) as handle:
                    # A manifest may hold several documents (a Kubernetes file); an action is one.
                    documents = [yaml.safe_load(handle)] if action else list(yaml.safe_load_all(handle))
            except yaml.YAMLError as error:
                problems.append(f"{path}: does not parse as YAML: {error}".replace("\n", " "))
                continue
            if action:
                counts["action"] += 1
                check_action(path, documents[0])
            else:
                counts["yaml"] += 1
        elif name.endswith(".sh") or re.match(r"#!\s*(/usr/bin/env\s+)?(/bin/|/usr/bin/)?(ba)?sh\b", line):
            counts["shell"] += 1
            run = subprocess.run(["bash", "-n", path], capture_output=True, text=True)
            if run.returncode != 0:
                problems.append(f"{path}: bash -n fails: {run.stderr.strip()}".replace("\n", " "))
        elif name.endswith(".py") or re.match(r"#!\s*(/usr/bin/env\s+)?(/usr/bin/)?python3?\b", line):
            counts["python"] += 1
            try:
                py_compile.compile(path, cfile=os.path.join(scratch, "compiled.pyc"), doraise=True)
            except py_compile.PyCompileError as error:
                problems.append(f"{path}: does not compile: {error.msg}".replace("\n", " "))

for problem in problems:
    print(problem)
print(", ".join(f"{count} {kind}" for kind, count in counts.items()) + " files checked")
sys.exit(1 if problems else 0)
PY
