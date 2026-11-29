#!/usr/bin/env python3
"""Warn about the changelog fragments added between a PR's merge base and head."""

import os
import re
import subprocess
import sys
from pathlib import PurePosixPath

import yaml

FRAGMENTS = ":(glob)packages/*/.changes/unreleased/*.yaml"
PR_FILENAME = re.compile(r"pr[0-9]+(?:-|\.yaml$)")
# Dispatch's issue-key shape. PR CI has no Dispatch project catalog.
ISSUE_KEY = re.compile(r"(?<![A-Za-z0-9])[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*(?![A-Za-z0-9])")
README_FORM = "Use the README.md form: --custom Issue=pr<number>."


def git(*args):
    return subprocess.check_output(["git", *args])


def warning(path, message):
    def escape(value):
        return value.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")

    path = escape(path).replace(":", "%3A").replace(",", "%2C")
    print(f"::warning file={path}::{escape(message)}")


def fragment_findings(path, data):
    findings = []
    filename = PurePosixPath(path).name
    if not PR_FILENAME.match(filename):
        issue = ISSUE_KEY.match(filename)
        findings.append(f"filename uses {issue[0] if issue else filename} instead of a PR number")

    fragment = yaml.load(data, Loader=yaml.BaseLoader)
    if isinstance(fragment, dict):
        fields = [fragment.get("body")]
        custom = fragment.get("custom")
        if isinstance(custom, dict):
            fields.extend(custom)
            fields.extend(custom.values())
        keys = {
            key for field in fields if isinstance(field, str)
            for key in ISSUE_KEY.findall(field) if not key.startswith("LEGION-")
        }
        if keys:
            findings.append(f"body or custom fields contain possible issue keys: {', '.join(sorted(keys))}")
    return findings


def main(base, head):
    try:
        # Match exact renames by blob ID without reading any existing fragment's contents.
        paths = git("diff", "--name-only", "-z", "--diff-filter=A", "--find-renames=100%",
                    base, head, "--", FRAGMENTS)
    except subprocess.CalledProcessError:
        print("::warning::Could not list the pull request's added changelog fragments.")
        return

    for raw_path in paths.split(b"\0")[:-1]:
        path = os.fsdecode(raw_path)
        try:
            findings = fragment_findings(path, git("show", f"{head}:{path}"))
        except (subprocess.CalledProcessError, yaml.YAMLError):
            warning(path, "Could not read this changelog fragment. " + README_FORM)
            continue
        if findings:
            warning(path, f"Changelog fragment {' and '.join(findings)}. {README_FORM}")
    print("Checked added changelog fragments.")


if __name__ == "__main__":
    main(*sys.argv[1:])
