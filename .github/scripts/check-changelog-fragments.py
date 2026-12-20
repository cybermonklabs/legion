#!/usr/bin/env python3
"""Warn about changelog fragments the GitHub PR merge adds to its first parent."""

import os
import re
import subprocess
import sys
from pathlib import PurePosixPath

import yaml

from ci_log_command import emit

FRAGMENTS = ":(glob)packages/*/.changes/unreleased/*.yaml"
PR_NUMBER = r"pr[0-9]+"
PR_FILENAME = re.compile(rf"{PR_NUMBER}(?:-|\.yaml$)")
LEGION_REF = re.compile(rb"refs/heads/legion/([A-Z][A-Z0-9]{1,9})-[1-9][0-9]*")
ANNOTATION_LIMIT = 10
README_FORM = "Use the README.md form: --custom Issue=pr<number>."


def git(*args):
    return subprocess.check_output(["git", *args])


def issue_pattern():
    refs = git("ls-remote", "origin", "refs/heads/legion/*")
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
        print(f"Changelog: {path}: {message}")
        if index > ANNOTATION_LIMIT:
            continue
        suffix = ""
        if index == ANNOTATION_LIMIT and len(warnings) > ANNOTATION_LIMIT:
            suffix = f" {len(warnings)} findings in total. See this step's log for the full list."
        emit("warning", f"{message}{suffix}", file=path)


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
