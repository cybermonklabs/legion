import argparse
import re
import sys
import xml.etree.ElementTree as ElementTree
from pathlib import Path


def bazel_rows(rows: Path, testlogs: Path) -> int:
    wanted = []
    for line in rows.read_text().splitlines()[1:]:
        fields = line.split("\t")
        if len(fields) < 7 or fields[1] != "bazel" or fields[5] != "treatment":
            continue
        target, test, subtests = fields[2], fields[3], fields[4]
        names = [test] if subtests == "-" else [f"{test}/{name}" for name in subtests.split(",")]
        wanted.extend((target, name) for name in names)
    if not wanted:
        print(f"{rows} names no bazel treatment row", file=sys.stderr)
        return 1
    failed = 0
    cases = {}
    for target, name in wanted:
        package, _, rule = target.removeprefix("//").partition(":")
        report = testlogs / package / rule / "test.xml"
        if report not in cases:
            cases[report] = {}
            if report.is_file():
                for case in ElementTree.parse(report).getroot().iter("testcase"):
                    if case.find("skipped") is not None:
                        outcome = "skipped"
                    elif case.find("failure") is not None or case.find("error") is not None:
                        outcome = "failed"
                    else:
                        outcome = "passed"
                    cases[report][case.get("name", "")] = outcome
        outcome = cases[report].get(name, "missing")
        print(f"{outcome}\t{target}\t{name}")
        if outcome != "passed":
            failed += 1
    if failed:
        print(f"{failed} of {len(wanted)} treatment cases did not pass", file=sys.stderr)
        return 1
    print(f"all {len(wanted)} treatment cases passed")
    return 0


def go_log(log: Path, test: str, want: str, expect: str) -> int:
    text = log.read_text(errors="replace") if log.is_file() else ""
    passed = re.search(rf"^\s*--- PASS: {re.escape(test)} ", text, re.MULTILINE) is not None
    failed = re.search(rf"^\s*--- FAIL: {re.escape(test)} ", text, re.MULTILINE) is not None
    if want == "pass":
        if passed and not failed:
            print(f"passed\t{test}")
            return 0
        print(f"{test} printed no --- PASS line in {log}: it is missing, skipped or failed", file=sys.stderr)
        return 1
    if passed or not failed:
        print(f"{test} did not fail under its fault (PASS line {passed}, FAIL line {failed}) in {log}", file=sys.stderr)
        return 1
    if re.search(expect, text) is None:
        print(f"{test} failed under its fault, but not at the assertion /{expect}/ in {log}", file=sys.stderr)
        return 1
    print(f"failed as expected\t{test}\t/{expect}/")
    return 0


def main() -> int:
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="command", required=True)
    rows = commands.add_parser("bazel-rows")
    rows.add_argument("rows", type=Path)
    rows.add_argument("testlogs", type=Path)
    log = commands.add_parser("go-log")
    log.add_argument("log", type=Path)
    log.add_argument("test")
    log.add_argument("want", choices=["pass", "fail"])
    log.add_argument("expect", nargs="?", default="")
    args = parser.parse_args()
    if args.command == "bazel-rows":
        return bazel_rows(args.rows, args.testlogs)
    if args.want == "fail" and not args.expect:
        parser.error("a fault run names the assertion it expects")
    return go_log(args.log, args.test, args.want, args.expect)


if __name__ == "__main__":
    sys.exit(main())
