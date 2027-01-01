#!/usr/bin/env python3
"""The check of //packages/activity:bun_test_clickhouse over Bun's JUnit report.

Each store test skips when it has no ClickHouse URL. The target gives every case the URL of the
server it starts, so a skipped case is a store test that no longer runs in CI: the check fails
the run when a case skips or when no case ran.
"""
import sys
import xml.etree.ElementTree as ElementTree

USAGE = "usage: clickhouse-cases-check.py <Bun's JUnit report>"


def say(text):
    print(f"clickhouse-cases-check: {text}", file=sys.stderr)


def title(case):
    name = " > ".join(part for part in (case.get("classname"), case.get("name")) if part)
    return f"{case.get('file') or '?'}: {name or '?'}"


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
    ran = len(cases) - len(skipped)
    failures = [f"skipped: {title(case)}" for case in skipped]
    declared = root.get("skipped", "0")
    if not skipped and declared != "0":
        failures.append(f"the report counts {declared} skipped cases and lists none of them")
    if ran == 0:
        failures.append("no case ran")
    if failures:
        for failure in failures:
            say(failure)
        say("each case runs against the target's ClickHouse server, so a skipped case is a store "
            "test that no longer runs in CI")
        return 1
    files = len({case.get("file") for case in cases})
    say(f"{ran} cases ran in {files} files, and none skipped")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
