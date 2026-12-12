#!/usr/bin/env python3
"""Read the outcomes of the forced control of found-rows-md lines 957 (found 950) and 1011.

Usage: row950-1011-reader.py <art dir> [--count N]

<art dir> holds what row950-1011.sh wrote: for each invocation <id>, <id>.log and <id>.exit.
--count is the runs of each manifest row the script made (3). The reader prints one line per
invocation, "<id> <outcome>: <reason>", then one verdict line, and writes verdict.json in <art
dir>. It exits 0 when every invocation has its required outcome, 1 when every invocation has an
outcome but one is not the required one, and 2 when any invocation has no outcome or is missing.

Outcomes:
  negative    a reverted-forced run that failed as the rows record: exit 1, the found-950 test's
              "--- FAIL:", the package's FAIL line, and in each of its subtests /v1/messages/publish
              and /v1/messages/send a "--- FAIL:" and one diagnostic holding "status = 503, want 413"
              and the bus's unanswered deadline; the forcing armed once, and in each subtest the
              route held once, released with the budget's own error, and answered with at least one
              late size-check read kept by the lock hold ("I8446-ANSWERED ... held_reads=N", N >= 1).
  pass        a run at M that passed: exit 0, the named test's "--- PASS:", the package's "ok" line,
              and, for the found-950 test, both subtests' "--- PASS:"; no hold of either kind. A fixed-forced
              run has the forcing armed once, an original run none.
  fail        a run with none of the no-outcome cases whose test passed where it must fail, or
              failed where it must pass.
  no-outcome  anything else: a build or setup failure ("[build failed]", "[setup failed]"), a
              missing log or exit status, a missing or extra result line, "--- SKIP:", "(cached)",
              "no tests to run", "panic:", "WARNING: DATA RACE", "test timed out", an outer timeout
              (exit 124), an exit status that disagrees with the log, a missing subtest line or
              diagnostic, or a forcing line count other than the row's. The "# <package>" lines
              that GODEBUG=checkfinalizers=1 makes the go command print before each compiler's
              output are no build failure.

The hook's marker lines ("I8446-FORCING armed", "I8446-HELD", "I8446-RELEASED", "I8446-ANSWERED")
count at the start of a line, or where the only text before them on the line is the start of the
runtime's checkfinalizers line (marker_line).
"""

import argparse
import json
import pathlib
import re
import sys

PACKAGE = "github.com/sjawhar/envoy/cmd/listener"
T950 = "TestMessageHandlersAnswerAMessageNATSCannotTakeWholeWith413"
T1011 = "TestSendAnswersServiceUnavailableWhenTheBusRefusesThePublish"
SUB950 = ("/v1/messages/publish", "/v1/messages/send")
UNANSWERED = "envoy: the message bus did not answer: context deadline exceeded"
DIAG950 = "status = 503, want 413"
SUBTEST_HEADER = re.compile(r"^=== (?:RUN|NAME|CONT|PAUSE)\s+(\S+)")
ARMED = "I8446-FORCING armed"
HELD = re.compile(r"^I8446-HELD topic=\S+$")
RELEASED = re.compile(r"^I8446-RELEASED topic=\S+ err=(.*)$")
ANSWERED = re.compile(r"^I8446-ANSWERED topic=\S+ held_reads=(\d+)$")
# The runtime writes its checkfinalizers line, println("checkfinalizers: queue:", fn,
# "finalizers +", cn, "cleanups") (runtime/mgc.go), to stderr one piece at a time, while the hook
# writes each marker line to stdout in one write; with both in one log, a marker line can land
# after any of those pieces, and the rest of the runtime's line then starts the next line.
RUNTIME_PIECES = re.compile(r"checkfinalizers: queue:(?: (?:\d+(?: (?:finalizers \+(?: (?:\d+(?: (?:cleanups)?)?)?)?)?)?)?)?")
MARKER = "I8446-"
NO_OUTCOME_MARKS = (
    ("--- SKIP:", "a test was skipped"),
    ("(cached)", "a cached result"),
    ("no tests to run", "no test ran"),
    ("WARNING: DATA RACE", "the race detector reported a race"),
    ("test timed out", "the test binary's alarm"),
    ("[build failed]", "the build failed"),
    ("[setup failed]", "the setup failed"),
)

# The manifest rows of plan v118's "The M branch", step 3, read as this control's runs.
KINDS = {
    "reverted-forced": {"test": T950, "want": "negative", "armed": 1, "held": 2},
    "fixed-forced": {"test": T950, "want": "pass", "armed": 1, "held": 0},
    "original-950": {"test": T950, "want": "pass", "armed": 0, "held": 0},
    "original-1011": {"test": T1011, "want": "pass", "armed": 0, "held": 0},
}


def kind_of(invocation_id):
    return invocation_id.rsplit("-", 1)[0]


def marker_line(line):
    """The hook marker line that line holds, or line itself.

    A line that starts with MARKER is a marker line as it stands. A line that starts with pieces of
    the runtime's checkfinalizers line (RUNTIME_PIECES) and holds nothing else before MARKER is
    that marker line. Any other line, one with other text before MARKER among them, is returned
    unchanged, so no pattern of a marker matches it.
    """
    if line.startswith(MARKER):
        return line
    pieces = RUNTIME_PIECES.match(line)
    if pieces and line.startswith(MARKER, pieces.end()):
        return line[pieces.end():]
    return line


def subtest_diagnostics(lines, test):
    """Map each subtest of test, by its name under test, to the lines printed under it."""
    found = {}
    current = None
    for line in lines:
        m = SUBTEST_HEADER.match(line)
        if m:
            current = m.group(1)
            continue
        if current and current.startswith(test + "/"):
            found.setdefault(current[len(test) + 1:], []).append(line)
    return found


def read_one(art, invocation_id):
    log_path = art / (invocation_id + ".log")
    exit_path = art / (invocation_id + ".exit")
    if not log_path.is_file() or not exit_path.is_file():
        return "no-outcome", "its log or exit status is missing"
    kind = kind_of(invocation_id)
    spec = KINDS.get(kind)
    if spec is None:
        return "no-outcome", "an invocation id of no known kind"
    text = log_path.read_text(errors="replace")
    lines = [marker_line(line) for line in text.splitlines()]
    try:
        code = int(exit_path.read_text().strip())
    except ValueError:
        return "no-outcome", "its exit status is not a number"
    test = spec["test"]

    if code == 124:
        return "no-outcome", "the outer timeout ended it (exit 124)"
    if code not in (0, 1):
        return "no-outcome", f"exit {code}"
    if any(line.startswith("panic:") for line in lines):
        return "no-outcome", "a panic"
    for mark, why in NO_OUTCOME_MARKS:
        if mark in text:
            return "no-outcome", why

    top_pass = [line for line in lines if line.startswith(f"--- PASS: {test} (")]
    top_fail = [line for line in lines if line.startswith(f"--- FAIL: {test} (")]
    other_top = [line for line in lines if re.match(r"^--- (PASS|FAIL): ", line) and not line.startswith((f"--- PASS: {test} (", f"--- FAIL: {test} ("))]
    pkg_ok = [line for line in lines if re.match(rf"^ok\s+{re.escape(PACKAGE)}\s", line)]
    pkg_fail = [line for line in lines if re.match(rf"^FAIL\s+{re.escape(PACKAGE)}\s", line)]
    if other_top:
        return "no-outcome", f"a result line of another test: {other_top[0]}"
    if len(top_pass) + len(top_fail) != 1:
        return "no-outcome", f"{len(top_pass)} --- PASS and {len(top_fail)} --- FAIL lines of {test}, want one"
    passed = bool(top_pass)
    if passed and (code != 0 or len(pkg_ok) != 1 or pkg_fail):
        return "no-outcome", f"--- PASS with exit {code}, {len(pkg_ok)} ok and {len(pkg_fail)} FAIL package lines"
    if not passed and (code != 1 or len(pkg_fail) != 1 or pkg_ok):
        return "no-outcome", f"--- FAIL with exit {code}, {len(pkg_ok)} ok and {len(pkg_fail)} FAIL package lines"

    armed = sum(1 for line in lines if line == ARMED)
    held = sum(1 for line in lines if HELD.match(line))
    released = [RELEASED.match(line).group(1) for line in lines if RELEASED.match(line)]
    answered = [int(ANSWERED.match(line).group(1)) for line in lines if ANSWERED.match(line)]
    if armed != spec["armed"]:
        return "no-outcome", f"{armed} '{ARMED}' lines, want {spec['armed']}"

    if spec["want"] == "negative":
        forced = (held == spec["held"] and len(released) == spec["held"] and len(answered) == spec["held"]
                  and all(kept >= 1 for kept in answered))
        if passed:
            if not forced:
                return "no-outcome", f"--- PASS at the base with {held} held routes and late reads kept {answered}: the forcing did not act"
            return "fail", "the test passed at the base under both holds"
        if held != spec["held"] or len(released) != spec["held"] or len(answered) != spec["held"]:
            return "no-outcome", f"{held} held, {len(released)} released and {len(answered)} answered routes, want {spec['held']} of each"
        if any(err != "context deadline exceeded" for err in released):
            return "no-outcome", f"a held route released with {released}"
        under = subtest_diagnostics(lines, test)
        for sub in SUB950:
            if not any(line.startswith(f"    --- FAIL: {test}/{sub} (") for line in lines):
                return "no-outcome", f"no --- FAIL of subtest {sub}"
            printed = under.get(sub, [])
            diag = [line for line in printed if DIAG950 in line and UNANSWERED in line]
            if len(diag) != 1:
                return "no-outcome", f"{len(diag)} recorded diagnostics under subtest {sub}, want one"
            if sum(1 for line in printed if HELD.match(line)) != 1:
                return "no-outcome", f"subtest {sub} did not hold its route exactly once"
            kept = [int(ANSWERED.match(line).group(1)) for line in printed if ANSWERED.match(line)]
            if len(kept) != 1 or kept[0] < 1:
                return "no-outcome", f"subtest {sub} answered with late reads kept {kept}, want one answer with at least one"
        return "negative", f"both subtests: {DIAG950} with {UNANSWERED}"

    if held != 0 or released or answered:
        return "no-outcome", f"{held} held, {len(released)} released and {len(answered)} answered routes at M, want none"
    if not passed:
        return "fail", "the test failed at M"
    if test == T950:
        for sub in SUB950:
            if not any(line.startswith(f"    --- PASS: {test}/{sub} (") for line in lines):
                return "no-outcome", f"no --- PASS of subtest {sub}"
    return "pass", "--- PASS and ok"


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("art")
    parser.add_argument("--count", type=int, default=3)
    args = parser.parse_args()
    art = pathlib.Path(args.art)
    wanted = [f"{kind}-{i}" for kind in KINDS for i in range(1, args.count + 1)]
    results = []
    for invocation_id in wanted:
        outcome, reason = read_one(art, invocation_id)
        want = KINDS[kind_of(invocation_id)]["want"]
        results.append({"id": invocation_id, "outcome": outcome, "want": want, "reason": reason})
        print(f"{invocation_id} {outcome}: {reason}")
    if any(r["outcome"] == "no-outcome" for r in results):
        verdict, status = "incomplete: an invocation has no outcome", 2
    elif all(r["outcome"] == r["want"] for r in results):
        verdict, status = "as required: B negative and M pass in every invocation", 0
    else:
        verdict, status = "not as required: an invocation has the opposite outcome", 1
    print(f"verdict: {verdict}")
    (art / "verdict.json").write_text(json.dumps({"count": args.count, "verdict": verdict, "results": results}, indent=2) + "\n")
    return status


if __name__ == "__main__":
    sys.exit(main())
