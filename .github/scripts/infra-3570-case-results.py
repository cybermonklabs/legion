import argparse
import re
import sys
import xml.etree.ElementTree as ElementTree
from pathlib import Path

GO_TEST = re.compile(r"^Test[A-Za-z0-9_]*$")
RANK = {"passed": 0, "skipped": 1, "failed": 2}


def treatment_rows(rows: Path) -> list[tuple[str, str]]:
    wanted = []
    for line in rows.read_text().splitlines()[1:]:
        fields = line.split("\t")
        if len(fields) < 7 or fields[1] != "bazel" or fields[5] != "treatment":
            continue
        target, test, subtests = fields[2], fields[3], fields[4]
        names = [test] if subtests == "-" else [f"{test}/{name}" for name in subtests.split(",")]
        wanted.extend((target, name) for name in names)
    return wanted


def go_rows(names: list[str]) -> bool:
    return all(GO_TEST.match(name.split("/", 1)[0]) for name in names)


def filters(rows: Path) -> int:
    by_target: dict[str, list[str]] = {}
    for target, name in treatment_rows(rows):
        by_target.setdefault(target, []).append(name)
    if not by_target:
        print(f"{rows} names no bazel treatment row", file=sys.stderr)
        return 1
    for target, names in sorted(by_target.items()):
        tests = sorted({name.split("/", 1)[0] for name in names})
        selector = "^(" + "|".join(tests) + ")$" if go_rows(names) else ""
        print(f"{target}\t{selector}")
    return 0


def report_of(testlogs: Path, target: str) -> Path:
    package, _, rule = target.removeprefix("//").partition(":")
    return testlogs / package / rule / "test.xml"


def outcomes(report: Path) -> dict[str, str]:
    found: dict[str, str] = {}
    if not report.is_file():
        return found
    for case in ElementTree.parse(report).getroot().iter("testcase"):
        if case.find("skipped") is not None:
            outcome = "skipped"
        elif case.find("failure") is not None or case.find("error") is not None:
            outcome = "failed"
        else:
            outcome = "passed"
        name, classname = case.get("name", ""), case.get("classname", "")
        for key in {name, f"{classname} {name}".strip()}:
            if key not in found or RANK[outcome] > RANK[found[key]]:
                found[key] = outcome
    return found


def in_sources(checkout: Path, target: str, name: str) -> bool:
    package = checkout / target.removeprefix("//").partition(":")[0]
    return any(name in path.read_text(errors="replace") for path in package.rglob("*.test.ts") if "node_modules" not in path.parts)


def bazel_rows(rows: Path, testlogs: Path, checkout: Path) -> int:
    wanted = treatment_rows(rows)
    if not wanted:
        print(f"{rows} names no bazel treatment row", file=sys.stderr)
        return 1
    failed = absent = 0
    cases: dict[Path, dict[str, str]] = {}
    for target, name in wanted:
        report = report_of(testlogs, target)
        if report not in cases:
            cases[report] = outcomes(report)
        outcome = cases[report].get(name, "missing")
        if outcome == "missing" and not go_rows([name]) and not in_sources(checkout, target, name):
            outcome = "not-at-revision"
            absent += 1
        print(f"{outcome}\t{target}\t{name}")
        if outcome not in ("passed", "not-at-revision"):
            failed += 1
    if absent:
        print(f"{absent} treatment cases name a test that no source of its package holds at this revision")
    if failed:
        print(f"{failed} of {len(wanted)} treatment cases did not pass", file=sys.stderr)
        return 1
    print(f"all {len(wanted) - absent} treatment cases at this revision passed")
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
    selectors = commands.add_parser("filters")
    selectors.add_argument("rows", type=Path)
    rows = commands.add_parser("bazel-rows")
    rows.add_argument("rows", type=Path)
    rows.add_argument("testlogs", type=Path)
    rows.add_argument("checkout", type=Path, nargs="?", default=Path("."))
    log = commands.add_parser("go-log")
    log.add_argument("log", type=Path)
    log.add_argument("test")
    log.add_argument("want", choices=["pass", "fail"])
    log.add_argument("expect", nargs="?", default="")
    args = parser.parse_args()
    if args.command == "filters":
        return filters(args.rows)
    if args.command == "bazel-rows":
        return bazel_rows(args.rows, args.testlogs, args.checkout)
    if args.want == "fail" and not args.expect:
        parser.error("a fault run names the assertion it expects")
    return go_log(args.log, args.test, args.want, args.expect)


if __name__ == "__main__":
    sys.exit(main())
