#!/usr/bin/env python3
"""Name the failed rows and missing results of one Dispatch repeat leg."""
import argparse
import html
import os
import re
import shlex
import sys
from pathlib import Path

sys.dont_write_bytecode = True
from bun_test_record import REPORTS_DIR, read_run, runs  # noqa: E402

ANSI = re.compile(r"\x1b\[[0-9;]*[A-Za-z]")
CRASH = re.compile(r"✗ (.+) \(worker crashed: ([^)]+)\)")
INTERRUPTED = re.compile(r"\s+(.+) \([^()]+\)")
CRASH_PREFIX = "clause 4: the --parallel worker running "
CRASH_SUFFIX = " crashed: the tests of that file it had not reported are not in the report"


def worker_causes(stderr: Path):
    """Bun writes the same JUnit failure for a crash and an interrupted worker."""
    crashed, interrupted = {}, set()
    in_interrupt = False
    if stderr.is_file():
        with stderr.open(encoding="utf-8", errors="replace") as stream:
            for line in stream:
                line = ANSI.sub("", line.rstrip("\n"))
                if match := CRASH.fullmatch(line):
                    crashed[os.path.normpath(match[1])] = match[2]
                if in_interrupt and (match := INTERRUPTED.fullmatch(line)):
                    interrupted.add(os.path.normpath(match[1]))
                else:
                    in_interrupt = line == "Interrupted while still running:"
    return crashed, interrupted


def cell(text: str) -> str:
    return html.escape(text).replace("|", "&#124;").replace("\n", "<br>")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--command", required=True, help="lane command with its target last, before seed and rerun flags")
    parser.add_argument("--seed", required=True)
    parser.add_argument("--rerun-each", required=True, type=int)
    parser.add_argument("--leg", required=True, type=Path)
    args = parser.parse_args()

    command = shlex.split(args.command)
    seed = args.seed or "UNKNOWN"
    flags = [f"--seed={seed}", f"--rerun-each={args.rerun_each}"]
    lane_command = shlex.join([*command, *flags])
    report_root = Path(os.environ["RUNNER_TEMP"]) / REPORTS_DIR / Path.cwd().relative_to(
        Path(os.environ["GITHUB_WORKSPACE"]).resolve())
    reports = runs(report_root)
    deadline = args.leg / "deadline.txt"
    leg = dict(line.split("=", 1) for line in deadline.read_text().splitlines() if "=" in line) if deadline.is_file() else {}
    crashed, interrupted = worker_causes(args.leg / "bun.stderr")

    results = []

    def add(result, reason, file=""):
        rerun = shlex.join([*command[:-1], file, *flags]) if file else lane_command
        results.append((result, file, reason, seed, rerun))

    stop = ""
    if leg.get("deadline") == "yes":
        stop = "the deadline stopped the leg"
    elif signal := leg.get("cancelled"):
        stop = f"the runner cancelled the leg ({signal})"
    if stop:
        detail = stop
        if leg.get("killed") == "yes":
            detail += "; KILL was needed"
        if not any(report.is_file() for report in reports):
            detail += "; which files ran is unknown"
        add("Stopped", detail)
    elif leg.get("killed") == "yes":
        add("Stopped", "timeout sent KILL")
    if pids := leg.get("survivors_alive"):
        add("Failed", f"the leg left live processes: {pids}")

    if not reports:
        add("UNKNOWN", "no run record: which files ran is unknown")
    for report in reports:
        rows, reasons = read_run(report, report.relative_to(report_root).as_posix())
        for row in rows:
            if row["status"] == "fail":
                add("Failed row", row["name"], row["file"])
        for reason in reasons:
            if reason.startswith(CRASH_PREFIX) and reason.endswith(CRASH_SUFFIX):
                file = reason[len(CRASH_PREFIX):-len(CRASH_SUFFIX)]
                key = os.path.normpath(file)
                if stop and key in interrupted:
                    cause = f"the file was running when {stop}"
                elif signal := crashed.get(key):
                    cause = f"worker crashed with {signal}"
                else:
                    cause = "worker ended with no result; cause unknown"
                add("Record not whole", f"clause 4: {cause}", file)
            else:
                add("Record not whole", f"{report.name}: {reason}")
        if not any(row["status"] in ("pass", "fail") for row in rows):
            add("UNKNOWN", f"{report.name}: no test result was read")

    if results:
        lines = ["| Result | File | Row or reason | Seed | Run again from the working directory |",
                 "| --- | --- | --- | --- | --- |"]
        lines.extend("| " + " | ".join(map(cell, result)) + " |" for result in results)
        text = "\n".join(lines) + "\n"
    else:
        text = "No failed rows.\n"
    print(text, end="")
    if summary := os.environ.get("GITHUB_STEP_SUMMARY"):
        with Path(summary).open("a", encoding="utf-8") as stream:
            stream.write(text)
    return int(bool(results))


if __name__ == "__main__":
    sys.exit(main())
