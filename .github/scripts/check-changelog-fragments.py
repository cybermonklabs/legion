#!/usr/bin/env python3
"""Warn about changelog fragments the GitHub PR merge adds to its first parent."""

import os
import re
import secrets
import subprocess
import sys
from pathlib import PurePosixPath

import yaml

FRAGMENTS = ":(glob)packages/*/.changes/unreleased/*.yaml"
PR_NUMBER = r"pr[0-9]+"
PR_FILENAME = re.compile(rf"{PR_NUMBER}(?:-|\.yaml$)")
LEGION_REF = re.compile(rb"refs/heads/legion/([A-Z][A-Z0-9]{1,9})-[1-9][0-9]*")
ANNOTATION_LIMIT = 10
README_FORM = "Use the README.md form: --custom Issue=pr<number>."


def git(*args):
    return subprocess.check_output(["git", *args])


def escape(value):
    return value.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")


def guarded(text):
    """Writes text to stderr inside a stop-commands block of its own, with the markers
    .github/scripts/ci-log-guard.sh writes, and nothing where text is empty: git writes a server's
    words on its stderr, and no line of them may become a workflow command."""
    if text:
        token = secrets.token_hex(16)
        sys.stderr.write(f"\n::stop-commands::{token}\n{text}\n::{token}::\n")


def issue_pattern():
    result = subprocess.run(["git", "ls-remote", "origin", "refs/heads/legion/*"],
                            stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
    guarded(result.stderr.decode(errors="replace"))
    result.check_returncode()
    refs = result.stdout
    projects = set()
    for line in refs.splitlines():
        match = LEGION_REF.fullmatch(line.partition(b"\t")[2])
        if match:
            projects.add(match[1].decode("ascii"))
    projects.difference_update({"LEGION", "ACME"})
    if not projects:
        return None
    alternatives = "|".join(sorted(projects))
    return re.compile(rf"(?<![A-Za-z0-9])(?:{alternatives})-[0-9]+(?![A-Za-z0-9])")


def report(warnings):
    for index, (path, reason) in enumerate(warnings, 1):
        message = f"{reason} {README_FORM}"
        # A log line is not a workflow command, even when a filename contains its delimiters.
        log = escape(f"{path}: {message}").replace("::", "%3A%3A").replace("##[", "%23%23%5B")
        print(f"Changelog: {log}")
        if index > ANNOTATION_LIMIT:
            continue
        suffix = ""
        if index == ANNOTATION_LIMIT and len(warnings) > ANNOTATION_LIMIT:
            suffix = f" {len(warnings)} findings in total. See this step's log for the full list."
        file_property = escape(path).replace(":", "%3A").replace(",", "%2C")
        annotation = f"{escape(reason)[:3000]} {README_FORM}{suffix}"
        print(f"::warning file={file_property}::{annotation}", file=sys.stderr)


def fragment_findings(path, data, issue_key):
    findings = []
    filename = PurePosixPath(path).name
    filename_keys = sorted(set(issue_key.findall(filename))) if issue_key else []
    if not PR_FILENAME.match(filename):
        findings.append(f"filename uses {', '.join(filename_keys) or filename} instead of a PR number")
    elif filename_keys:
        findings.append(f"filename names {', '.join(filename_keys)}")

    try:
        fragment = yaml.load(data, Loader=yaml.BaseLoader)
    except yaml.YAMLError:
        return findings + ["could not read its YAML"]
    if isinstance(fragment, dict):
        fields = [fragment.get("body")]
        custom = fragment.get("custom")
        if isinstance(custom, dict):
            for key, value in custom.items():
                if key != "Issue":
                    fields.extend((key, value))
            issue = custom.get("Issue")
        else:
            issue = None
        if not isinstance(issue, str) or not re.fullmatch(PR_NUMBER, issue):
            description = "is missing" if issue is None else f"uses {issue!r} instead of a PR number"
            findings.append(f"custom Issue {description}")
        if issue_key:
            keys = {
                key for field in fields if isinstance(field, str)
                for key in issue_key.findall(field)
            }
            if keys:
                findings.append(f"body or custom fields name {', '.join(sorted(keys))}")
    return findings


def main(base, head):
    # Match exact renames by blob ID without reading any existing fragment's contents.
    paths = git("diff", "--name-only", "-z", "--diff-filter=A", "--find-renames=100%",
                base, head, "--", FRAGMENTS)
    issue_key = issue_pattern() if paths else None

    warnings = []
    for raw_path in paths.split(b"\0")[:-1]:
        path = os.fsdecode(raw_path)
        findings = fragment_findings(path, git("show", f"{head}:{path}"), issue_key)
        if findings:
            warnings.append((path, f"Changelog fragment {' and '.join(findings)}."))
    report(warnings)
    print("Checked added changelog fragments.")


if __name__ == "__main__":
    main(*sys.argv[1:])
