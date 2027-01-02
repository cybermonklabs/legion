#!/usr/bin/env python3
"""The check of //packages/activity:bun_test_clickhouse over Bun's JUnit report.

Each store test skips when it has no ClickHouse URL. The target gives every case the URL of the
server it starts, so a skipped case is a store test that no longer runs in CI. Bun leaves a file
that registers no case out of its report, and passes a case that returns before it asserts. So
the check fails the run when a case skips, when no case ran, when a store test file under the
run's directory (the target's copy, which holds its srcs) has no case that ran, or when a case
that ran made no assertion. A `.only` left in a store test file leaves the file's other cases out
of the report, and Bun stops it only where `CI=true`; so the check also fails a store test file
whose code registers one, whatever `CI` holds.
"""
import os
import re
import sys
import xml.etree.ElementTree as ElementTree

USAGE = "usage: clickhouse-cases-check.py <Bun's JUnit report>"
SUFFIX = ".clickhouse.test.ts"
# `test.only(`, `describe.only(`, `it.only.each(` and the like, outside a line comment.
ONLY = re.compile(r"^(?:(?!//).)*?\b(?:test|it|describe)\b[\w.]*\.only\b\s*[(.]")


def say(text):
    print(f"clickhouse-cases-check: {text}", file=sys.stderr)


def title(case):
    name = " > ".join(part for part in (case.get("classname"), case.get("name")) if part)
    return f"{case.get('file') or '?'}: {name or '?'}"


def store_files(directory):
    """The store test files under the directory, by their path from it, outside node_modules."""
    found = set()
    for folder, folders, files in os.walk(directory):
        folders[:] = [name for name in folders if name != "node_modules"]
        for name in files:
            if name.endswith(SUFFIX):
                path = os.path.relpath(os.path.join(folder, name), directory)
                found.add(path.replace(os.sep, "/"))
    return found


def only_lines(path):
    """The lines of the file at `path` whose code registers a `.only` case or group."""
    with open(path, encoding="utf-8") as text:
        return [number for number, line in enumerate(text, 1) if ONLY.search(line)]


def main(argv):
    if len(argv) != 2:
        say(USAGE)
        return 2
    report = argv[1]
    try:
        root = ElementTree.parse(report).getroot()
    except (ElementTree.ParseError, OSError) as error:
        say(f"the report {report} cannot be read: {error}")
        return 2
    if root.tag != "testsuites":
        say(f"the report {report} has the root <{root.tag}>, not Bun's <testsuites>")
        return 2

    cases = list(root.iter("testcase"))
    skipped = [case for case in cases if case.find("skipped") is not None]
    ran = [case for case in cases if case.find("skipped") is None]
    failures = [f"skipped: {title(case)}" for case in skipped]
    declared = root.get("skipped", "0")
    if not skipped and declared != "0":
        failures.append(f"the report counts {declared} skipped cases and lists none of them")
    if not ran:
        failures.append("no case ran")
    failures += [
        f"no assertion: {title(case)}" for case in ran if case.get("assertions", "0") == "0"
    ]
    expected = store_files(".")
    if not expected:
        failures.append(f"no store test file (*{SUFFIX}) is under {os.getcwd()}")
    files = {case.get("file") for case in ran}
    failures += [f"no case ran in {path}" for path in sorted(expected - files)]
    failures += [
        f"{path}:{line} registers .only, which leaves the file's other cases out"
        for path in sorted(expected)
        for line in only_lines(path)
    ]
    if failures:
        for failure in failures:
            say(failure)
        say("each case runs against the target's ClickHouse server, so a skipped case, a store "
            "test file with no case that ran, or a case with no assertion is a store test that no "
            "longer runs in CI")
        return 1
    say(f"{len(ran)} cases ran in {len(files)} files, each with an assertion, and none skipped")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
