"""Build the scratch workflow of INFRA-7846's W10 items 1 and 2 from the real workflow files of the
branch, so each install step and the `changes` job run with their own text and limits.

python3 gen-item12.py <repository root> > scratch-item12.yaml
"""
import copy
import sys

import yaml

root = sys.argv[1]
ci = yaml.safe_load(open(f"{root}/.github/workflows/ci.yaml"))
client = yaml.safe_load(open(f"{root}/.github/workflows/ci-job-envoy-client.yaml"))


def standin(first_only):
    """A step that puts a stand-in bun first on PATH: its `install` sleeps past every bound."""
    stall = ('if [ "$1" = install ] && [ ! -e "$state" ]; then touch "$state"; '
             if first_only else 'if [ "$1" = install ]; then ')
    return {
        "name": "Plant a stand-in bun that stalls " + ("the first install" if first_only else "every install"),
        "run": "\n".join([
            'real=$(command -v bun)',
            'dir="$RUNNER_TEMP/standin"',
            'mkdir -p "$dir"',
            "{",
            "  echo '#!/usr/bin/env bash'",
            '  echo "state=$dir/stalled"',
            "  echo '" + stall + 'echo "stand-in bun: $* stalls at $(date -u +%FT%T.%3NZ)"; exec sleep 600; fi\'',
            '  echo "exec $real \\"\\$@\\""',
            '} > "$dir/bun"',
            'chmod +x "$dir/bun"',
            'cat "$dir/bun"',
            'echo "$dir" >> "$GITHUB_PATH"',
        ]),
    }


report = {
    "name": "Report what the job left",
    "if": "always()",
    "run": "\n".join([
        'for f in "$RUNNER_TEMP/ci-filters.yaml" "$RUNNER_TEMP/ci-filters.computed.yaml"; do',
        '  if [ -e "$f" ]; then echo "present: $f, $(wc -c < "$f") bytes, FAIL-OPEN lines: $(grep -c FAIL-OPEN "$f" || true)"; '
        'else echo "absent: $f"; fi',
        "done",
        'if [ -x node_modules/.bin/tsgo ]; then echo "tsgo installed: $(node_modules/.bin/tsgo --version 2>&1 | head -1)"; '
        'else echo "tsgo not installed"; fi',
        'date -u +"job ends at %FT%T.%3NZ"',
    ]),
}


def changes_job(first_only):
    src = ci["jobs"]["changes"]
    job = {k: copy.deepcopy(v) for k, v in src.items() if k not in ("outputs", "if")}  # the scratch pull request is a draft
    steps = []
    for step in job["steps"]:
        for key, value in list(step.get("env", {}).items()):
            if "inputs." in str(value):
                step["env"][key] = ""  # a workflow_dispatch input, empty on a pull request
        if step.get("name") == "Keep the filters this run computed":
            break  # an artifact of the same name in two jobs collides; the generation is the last step read
        steps.append(step)
        if step.get("name") == "Setup Bun":
            steps.append(standin(first_only))
    assert any(s.get("name") == "Install dependencies" for s in steps)
    assert steps[-1].get("id") == "generate", steps[-1]
    job["steps"] = steps + [report]
    return job


def client_install_job():
    src = client["jobs"]
    (name, job), = src.items()
    steps = []
    for step in job["steps"]:
        steps.append(copy.deepcopy(step))
        if "install-frozen-bun.sh" in str(step.get("run", "")):
            break
        if "setup-bun" in str(step.get("uses", "")):
            steps.append(standin(False))
    assert "install-frozen-bun.sh" in steps[-1]["run"], steps[-1]
    out = {k: copy.deepcopy(v) for k, v in job.items() if k not in ("steps", "needs", "if", "outputs")}
    out["steps"] = steps + [report]
    return out


def literal(dumper, text):
    style = "|" if "\n" in text else None
    return dumper.represent_scalar("tag:yaml.org,2002:str", text, style=style)


yaml.SafeDumper.add_representer(str, literal)

doc = {
    "name": "scratch INFRA-7846",
    "on": "pull_request",
    "permissions": {"contents": "read", "actions": "read"},
    "jobs": {
        "changes-stall-both": changes_job(False),
        "changes-stall-first": changes_job(True),
        "client-install-stall": client_install_job(),
    },
}
print("# Scratch controls of INFRA-7846 (plan W10 items 1 and 2). Not to be merged.")
print("# Generated from the branch's ci.yaml and ci-job-envoy-client.yaml.")
print(yaml.safe_dump(doc, sort_keys=False, width=200).replace("'on':", "on:"))
