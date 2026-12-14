#!/usr/bin/env python3
"""Compares the after-code key matrix's candidate run with its old-rule control.

Usage: python3 compare-runs.py <candidate playwright-report.json> <old-rule playwright-report.json>

Prints each run's totals, the tests whose status differs between the runs, the candidate's
failures grouped by their first error line, and the cells that recorded a known defect.
"""
import collections
import json
import re
import sys

ANSI = re.compile(r"\x1b\[[0-9;]*m")


def tests(report):
    found = {}

    def walk(suite):
        for spec in suite.get("specs", []):
            for test in spec.get("tests", []):
                results = test.get("results", [])
                last = results[-1] if results else {}
                errors = [ANSI.sub("", e.get("message", "")) for e in last.get("errors", [])]
                found[spec["title"]] = {
                    "status": test.get("status"),
                    "first_error": errors[0].splitlines()[0] if errors and errors[0] else "",
                    "known": [a.get("description", "") for a in test.get("annotations", []) + last.get("annotations", [])
                              if a.get("type") == "known defect"],
                }
        for child in suite.get("suites", []):
            walk(child)

    for suite in report.get("suites", []):
        walk(suite)
    return found


def main(candidate_path, control_path):
    runs = {}
    for name, path in (("candidate", candidate_path), ("old-rule", control_path)):
        report = json.load(open(path))
        runs[name] = tests(report)
        print(name, json.dumps(report.get("stats", {}), sort_keys=True))
        print("  statuses", dict(collections.Counter(t["status"] for t in runs[name].values())))
    cand, ctl = runs["candidate"], runs["old-rule"]
    print("titles only in one run:", sorted(set(cand) ^ set(ctl)))
    differ = sorted(t for t in set(cand) & set(ctl) if cand[t]["status"] != ctl[t]["status"])
    print(f"status differs in {len(differ)} tests")
    for title in differ:
        print(f"  {cand[title]['status']:>10} candidate | {ctl[title]['status']:>10} old-rule | {title}")
    print("candidate failures by first error:")
    groups = collections.Counter(t["first_error"][:160] for t in cand.values() if t["status"] == "unexpected")
    for line, count in groups.most_common():
        print(f"  {count:4d} {line}")
    print("candidate cells that recorded a known defect:")
    known = collections.Counter(re.sub(r"^(indented|fenced): ", "", k) for t in cand.values() for k in t["known"])
    for line, count in known.most_common():
        print(f"  {count:4d} {line}")


if __name__ == "__main__":
    main(*sys.argv[1:])
