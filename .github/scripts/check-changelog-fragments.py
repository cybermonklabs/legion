#!/usr/bin/env python3
"""Warn about changelog fragments the GitHub PR merge adds to its first parent."""

import os
import re
import subprocess
import sys
from pathlib import PurePosixPath

import yaml

FRAGMENTS = ":(glob)packages/*/.changes/unreleased/*.yaml"
PR_NUMBER = r"pr[0-9]+"
PR_FILENAME = re.compile(rf"{PR_NUMBER}(?:-|\.yaml$)")
ANNOTATION_LIMIT = 10
README_FORM = "Use the README.md form: --custom Issue=pr<number>."


def git(*args):
    return subprocess.check_output(["git", *args])


def escape(value):
    return value.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")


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
        print(f"::warning file={file_property}::{annotation}")


def fragment_findings(path, data):
    findings = []
    filename = PurePosixPath(path).name
    if not PR_FILENAME.match(filename):
        findings.append(f"filename uses {filename} instead of a PR number")

    try:
        fragment = yaml.load(data, Loader=yaml.BaseLoader)
    except yaml.YAMLError:
        return findings + ["could not read its YAML"]
    if isinstance(fragment, dict):
        custom = fragment.get("custom")
        issue = custom.get("Issue") if isinstance(custom, dict) else None
        if not isinstance(issue, str) or not re.fullmatch(PR_NUMBER, issue):
            description = "is missing" if issue is None else f"uses {issue!r} instead of a PR number"
            findings.append(f"custom Issue {description}")
    return findings


def main(base, head):
    # Match exact renames by blob ID without reading any existing fragment's contents.
    paths = git("diff", "--name-only", "-z", "--diff-filter=A", "--find-renames=100%",
                base, head, "--", FRAGMENTS)

    warnings = []
    for raw_path in paths.split(b"\0")[:-1]:
        path = os.fsdecode(raw_path)
        findings = fragment_findings(path, git("show", f"{head}:{path}"))
        if findings:
            warnings.append((path, f"Changelog fragment {' and '.join(findings)}."))
    report(warnings)
    print("Checked added changelog fragments.")


if __name__ == "__main__":
    main(*sys.argv[1:])
