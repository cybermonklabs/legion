#!/usr/bin/env python3
"""Print the pull request numbers represented by one tested head or first-parent range."""

import re
import subprocess
import sys


SQUASH_SUBJECT = re.compile(r"\(#([1-9][0-9]*)\)$")
STAGING_SUBJECT = re.compile(r"^merge group: #([1-9][0-9]*) at [0-9a-f]+$")


def numbers(base, head, pull_request, directory="."):
    if pull_request:
        if not re.fullmatch(r"[1-9][0-9]*", pull_request):
            raise ValueError("the pull request event names no single positive decimal number")
        return [int(pull_request)]
    subjects = subprocess.check_output(
        ["git", "-C", directory, "log", "--first-parent", "--format=%s", f"{base}..{head}"], text=True
    )
    found = set()
    for subject in subjects.splitlines():
        if match := SQUASH_SUBJECT.search(subject) or STAGING_SUBJECT.match(subject):
            found.add(int(match[1]))
    return sorted(found)


def main(args):
    if len(args) != 3:
        raise ValueError("usage: ci-pull-requests.py <base> <head> <pull-request-or-empty>")
    print(" ".join(str(number) for number in numbers(*args)))


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except (ValueError, OSError, subprocess.CalledProcessError) as error:
        sys.exit(f"ci-pull-requests: {error}")
