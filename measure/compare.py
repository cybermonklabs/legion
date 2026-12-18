#!/usr/bin/env python3
"""The comparison of a matched R3 trial: for each target, its time in each Job of each side, read
from the side's bazel.log (Bazel's "PASSED in" time, the test's own run) and from its test.xml (the
sum of the top-level tests' times, which go test -json reports and the build cache does not change).
Never merged.

Usage: measure/compare.py <side>=<out dir>[,<out dir>...] ...

The spread of a side is the larger of its Jobs' times less the smaller, the run-to-run spread the
line is held to; the difference is the trial side's mean less the first side's mean.
"""
import pathlib
import re
import sys
import xml.etree.ElementTree as ET

OUTCOME = re.compile(r"^(//\S+)\s+(PASSED|FAILED|FLAKY|TIMEOUT|NO STATUS)(?: in (?:\d+ out of \d+ in )?([\d.]+)s)?")


def bazel_times(out):
    times = {}
    for line in (out / "bazel.log").read_text(errors="replace").splitlines():
        m = OUTCOME.match(line)
        if m:
            times[m.group(1)] = (m.group(2), float(m.group(3)) if m.group(3) else None)
    return times


def tests_seconds(out, label):
    package, name = label[2:].split(":")
    path = out / "testlogs" / package / name / "test.xml"
    if not path.exists():
        return None
    root = ET.parse(path).getroot()
    total = 0.0
    for case in root.iter("testcase"):
        if "/" not in case.get("name", ""):
            total += float(case.get("time") or 0)
    return total


def main():
    sides = []
    for spec in sys.argv[1:]:
        name, dirs = spec.split("=", 1)
        sides.append((name, [pathlib.Path(d) for d in dirs.split(",")]))
    labels = sorted({label for _, dirs in sides for d in dirs for label in bazel_times(d)})
    print("| Target | " + " | ".join(f"{n} Jobs (s) | {n} mean | {n} spread" for n, _ in sides) + " | Difference of means |")
    print("|---|" + "---|---|---|" * len(sides) + "---|")
    for label in labels:
        cells, means = [], []
        for _, dirs in sides:
            runs = [bazel_times(d).get(label, ("missing", None)) for d in dirs]
            values = [t for status, t in runs if status == "PASSED" and t is not None]
            shown = ", ".join(f"{t:.1f}" if status == "PASSED" else status.lower() for status, t in runs)
            if len(values) == len(runs):
                mean = sum(values) / len(values)
                cells += [shown, f"{mean:.1f}", f"{max(values) - min(values):.1f}"]
                means.append(mean)
            else:
                cells += [shown, "not read: a Job did not pass", ""]
                means.append(None)
        diff = f"{means[-1] - means[0]:+.1f}" if len(means) > 1 and None not in (means[0], means[-1]) else ""
        print(f"| {label} | " + " | ".join(cells) + f" | {diff} |")
    print("\nTop-level tests' summed times from test.xml (s):\n")
    for label in labels:
        row = []
        for name, dirs in sides:
            row.append(name + " " + ", ".join(f"{s:.1f}" if s is not None else "missing" for s in (tests_seconds(d, label) for d in dirs)))
        print(f"- {label}: " + "; ".join(row))


if __name__ == "__main__":
    main()
