#!/usr/bin/env python3
"""Reads what the workflows of one commit may do, for the record made before that commit is pushed.

    read-permissions.py <repository> <commit>

It reads every file under .github/workflows/ at <commit> of the git repository <repository>, and prints, for each:
its triggers, the top-level permissions, and for each job its permissions, any `environment:`, and each step with what
it does with GitHub: a checkout (and whether it keeps its credentials), an artifact upload or download, another
action, or a `run:` and the GitHub write commands it holds; then every `secrets.`, `vars.`, `github.token` and
`environment` reference with its line. It needs PyYAML.

It fails (exit 1) on a permission other than `contents: read`, at the top or on a job, or a job that declares none;
on any secret or `github.token` reference; on any job environment; on a job that calls a reusable workflow; and on any
step that writes or publishes: an action other than legion's pinned checkout, upload-artifact and download-artifact,
or a `run:` with a GitHub write command (gh release, gh api with a write method or fields, git push, curl with a write
method or a body, and the like). Uploading an artifact is allowed.
"""
import re
import subprocess
import sys

import yaml

READ_ONLY = {"contents": "read"}
ACTIONS = {
    "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1": "checkout",
    "actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a": "artifact upload",
    "actions/download-artifact@3e5f45b2cfb9172054b4087a40e8e0b5a5461e7c": "artifact download",
}
WRITES = [
    (r"\bgh\s+release\b", "gh release"),
    (r"\bgh\s+api\b[^\n]*(-X|--method)\s*(POST|PUT|PATCH|DELETE)", "gh api with a write method"),
    (r"\bgh\s+api\b[^\n]*\s(-f|-F|--field|--raw-field|--input)\s", "gh api with fields, which POSTs"),
    (r"\bgh\s+(workflow\s+run|run\s+(rerun|cancel|delete)|pr|issue|repo|secret|variable|cache|label|gist)\b",
     "a gh command that writes"),
    (r"\bgit\s+push\b", "git push"),
    (r"\bgit\s+tag\b", "git tag"),
    (r"\bcurl\b[^\n]*(-X|--request)\s*(POST|PUT|PATCH|DELETE)", "curl with a write method"),
    (r"\bcurl\b[^\n]*\s(-d|--data[a-z-]*|-F|--form|-T|--upload-file|--json)\s", "curl with a body"),
    (r"\b(GITHUB_TOKEN|GH_TOKEN|ACTIONS_RUNTIME_TOKEN|ACTIONS_CACHE_URL|ACTIONS_ID_TOKEN_REQUEST_TOKEN)\b",
     "a token variable"),
]
REFERENCES = [
    (r"\bsecrets\s*\.|\bsecrets\s*\[|\bsecrets\s*:\s*inherit\b", "secret", True),
    (r"\bgithub\s*\.\s*token\b", "github.token", True),
    (r"\bvars\s*\.", "vars", False),
    (r"^\s*environment\s*:", "environment", True),
]


def load(text):
    loaded = yaml.safe_load(text)
    # YAML 1.1 reads the key `on` as true.
    if True in loaded:
        loaded["on"] = loaded.pop(True)
    return loaded


def main():
    if len(sys.argv) != 3:
        sys.exit("usage: read-permissions.py <repository> <commit>")
    repo, commit = sys.argv[1:]
    full = subprocess.run(["git", "-C", repo, "rev-parse", "--verify", f"{commit}^{{commit}}"], check=True,
                          capture_output=True, text=True).stdout.strip()
    names = subprocess.run(["git", "-C", repo, "ls-tree", "-r", "--name-only", full, "--", ".github/workflows/"],
                           check=True, capture_output=True, text=True).stdout.split()
    faults = []
    print(f"commit {full}: {len(names)} workflow file(s)")
    for name in names:
        text = subprocess.run(["git", "-C", repo, "show", f"{full}:{name}"], check=True, capture_output=True,
                              text=True).stdout
        workflow = load(text)
        print(f"\n{name}")
        print(f"  on: {workflow.get('on')!r}")
        top = workflow.get("permissions")
        print(f"  permissions: {top!r}")
        if top != READ_ONLY:
            faults.append(f"{name}: top-level permissions are {top!r}, not {READ_ONLY!r}")
        for job_id, job in (workflow.get("jobs") or {}).items():
            perms = job.get("permissions")
            print(f"  job {job_id} ({job.get('name', job_id)}): permissions {perms!r}, runs-on {job.get('runs-on')!r}")
            if perms != READ_ONLY:
                faults.append(f"{name}: job {job_id} has permissions {perms!r}, not {READ_ONLY!r}")
            if "environment" in job:
                print(f"    environment: {job['environment']!r}")
                faults.append(f"{name}: job {job_id} has environment {job['environment']!r}")
            if "uses" in job:
                print(f"    calls the reusable workflow {job['uses']}")
                faults.append(f"{name}: job {job_id} calls the reusable workflow {job['uses']}")
            for number, step in enumerate(job.get("steps") or [], 1):
                label = f"    step {number} {step.get('name', '')!r}:"
                if "uses" in step:
                    kind = ACTIONS.get(step["uses"])
                    if kind is None:
                        print(f"{label} uses {step['uses']}, an action outside legion's pinned three")
                        faults.append(f"{name}: job {job_id} step {number} uses {step['uses']}")
                        continue
                    detail = ""
                    if kind == "checkout":
                        w = step.get("with") or {}
                        kept = w.get("persist-credentials") is not False
                        detail = (f" of {w.get('repository', 'this repository')} at {w.get('ref', 'the run commit')}"
                                  f" into {w.get('path', '.')}, {'keeping' if kept else 'dropping'} its credentials")
                    print(f"{label} {kind}{detail}")
                elif "run" in step:
                    hits = sorted({what for pattern, what in WRITES if re.search(pattern, step["run"])})
                    print(f"{label} run, {'writes: ' + ', '.join(hits) if hits else 'no GitHub write command'}")
                    for what in hits:
                        faults.append(f"{name}: job {job_id} step {number} runs {what}")
                else:
                    print(f"{label} neither uses nor run")
        for number, line in enumerate(text.splitlines(), 1):
            for pattern, what, fatal in REFERENCES:
                if re.search(pattern, line):
                    print(f"  line {number}: a {what} reference: {line.strip()}")
                    if fatal:
                        faults.append(f"{name}:{number}: a {what} reference")
    print()
    for fault in faults:
        print(f"FAULT {fault}")
    print(f"read-permissions.py: {len(faults)} fault(s) at {full}")
    return 1 if faults else 0


if __name__ == "__main__":
    sys.exit(main())
