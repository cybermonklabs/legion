#!/usr/bin/env python3
"""The output of the steps of the one `uses: ./.github/actions/install-mise` in a GitHub job log.

    install-log.py <job log> <out dir>

A job log writes a composite action as an outer `##[group]Run ./.github/actions/install-mise`
group (its `with:` and `env:`), then each of the action's own steps between
`##[start-action display=<name>;id=<id>]` and `##[end-action id=<id>;outcome=<outcome>;...]`.
A step that runs first echoes its script, or its action's inputs, in a `##[group]Run ...` group;
that echo is the step's source, not its output, and is left out. Every line outside the action
(the stage step's own ci_tools_fetch lines among them) is left out too. Each kept line loses its
timestamp and its ANSI colour codes, so a pattern reads the words a person reads.

Writes <out dir>/<step>.log for each of install-mise's four steps (row, action, fallback,
tools), all.log with the output of all four, and steps.tsv (step, id, outcome, lines). Exits 1,
naming why, unless the log holds exactly one such action, each of whose steps this script knows
and each of which ended; a step it does not know means the proof's reading of install-mise is
stale.
"""
import os
import re
import sys

from ansi import AnsiStripper

OUTER = "##[group]Run ./.github/actions/install-mise"
START = re.compile(r"^##\[start-action display=(?P<display>.*);id=(?P<id>[^;\]]+)\]$")
END = re.compile(r"^##\[end-action id=(?P<id>[^;\]]+);outcome=(?P<outcome>[^;\]]+)")
STAMP = re.compile(r"^\ufeff?\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z ?")


def step_of(display):
    """The name this proof gives a step of install-mise, by the display name the log prints."""
    if display == "Read the mise row of this runner":
        return "row"
    if display.startswith("Run jdx/mise-action@"):
        return "action"
    if display == "Install mise from the row where the action did not":
        return "fallback"
    if display == "Install the tools beside mise":
        return "tools"
    return None


def main():
    if len(sys.argv) != 3:
        print("install-log.py takes a job log and an output directory", file=sys.stderr)
        return 2
    path, out = sys.argv[1], sys.argv[2]
    os.makedirs(out, exist_ok=True)
    lines = open(path, encoding="utf-8", errors="replace")
    stripper = AnsiStripper()
    state, invocations, current = "out", 0, None
    steps, order, problems = {}, [], []
    for raw in lines:
        text = stripper.feed(raw.encode("utf-8")).decode("utf-8").rstrip("\r\n")
        text = STAMP.sub("", text, count=1)
        if state in ("out", "between") and text == OUTER:
            invocations += 1
            state = "header"
            continue
        if state == "out":
            continue
        if state == "header":
            if text == "##[endgroup]":
                state = "between"
            continue
        if state == "between":
            match = START.match(text)
            if not match:
                state = "out"
                continue
            name = step_of(match["display"])
            if name is None:
                problems.append(f"install-mise has a step this proof does not know: {match['display']!r}")
                name = f"unknown-{len(order) + 1}"
            current = {"name": name, "id": match["id"], "outcome": None, "lines": []}
            steps.setdefault(name, []).append(current)
            order.append(current)
            state = "first"
            continue
        if state == "first":
            state = "step"
            if text.startswith("##[group]Run "):
                state = "echo"
                continue
        if state == "echo":
            if text == "##[endgroup]":
                state = "step"
            continue
        match = END.match(text)
        if match and match["id"] == current["id"]:
            current["outcome"] = match["outcome"]
            state = "between"
            continue
        current["lines"].append(text)
    lines.close()
    if invocations != 1:
        problems.append(f"the log holds {invocations} runs of ./.github/actions/install-mise, not one")
    if not order:
        problems.append("the log holds no step of install-mise between start-action and end-action records")
    for step in order:
        if step["outcome"] is None:
            problems.append(f"install-mise's step {step['name']} ({step['id']}) has no end-action record")
    for name, runs in steps.items():
        if len(runs) != 1:
            problems.append(f"install-mise's step {name} ran {len(runs)} times")
    with open(os.path.join(out, "steps.tsv"), "w") as tsv, open(os.path.join(out, "all.log"), "w") as everything:
        for step in order:
            tsv.write(f"{step['name']}\t{step['id']}\t{step['outcome']}\t{len(step['lines'])}\n")
            body = "".join(line + "\n" for line in step["lines"])
            everything.write(body)
            with open(os.path.join(out, f"{step['name']}.log"), "w") as handle:
                handle.write(body)
    for step in order:
        print(f"install-mise step {step['name']} ({step['id']}): {step['outcome']}, {len(step['lines'])} line(s)")
    for problem in problems:
        print(f"install-log.py: {problem}", file=sys.stderr)
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
