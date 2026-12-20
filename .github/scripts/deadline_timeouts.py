#!/usr/bin/env python3
"""deadline_timeouts.py [--rules FILE]: fail when a test's deadline is longer than its Bazel timeout.

A test given a deadline (bazel/sh/defs.bzl, deadline_test) carries the tag deadline:<seconds>, the
deadline its BUILD call declares. Bazel ends every test at its timeout's seconds, so a test whose
deadline is longer than those seconds runs under the timeout and never reaches its deadline: the
deadline that the BUILD call shows the reader, and that a Go test's waits budget from through
t.Deadline(), is not the bound it runs under. The check reads each test's timeout as Bazel applies
it: its `timeout` where its rule sets one, else the one its `size` implies, else Bazel's default
(moderate, as a medium test). The test macros give each test they write the timeout it runs under,
so the timeout a macro picks (go_vet_darwin's long) and the one a go_test_part takes from its base
count as Bazel sees them, not as the BUILD call spells them. A call that gives neither a timeout nor
a size gets the timeout the macros choose for it, and the check holds that one to the deadline.

The seconds of each category are .bazelrc's --test_timeout (60, 300, 900, 4200). A test fails by
label, naming its deadline, its timeout and the shortest category that holds the deadline. A test
with more than one deadline tag, or one that is no whole number, is unreadable. A test tagged
deadline-cut is a fixture of the test macros that holds how they run a test whose deadline is longer
than its timeout, so its deadline is longer on purpose: the check reads no such test.

The tests are every rule whose class ends in _test, a manual one too, read from the one answer every
graph check reads (bazel_patterns.RuleGraph.load): under graph-checks.sh, whose --rules FILE names
the file the checks share, it reads the answer an earlier check wrote, and asks Bazel only where none
did. Run by itself, it asks Bazel. BAZEL names the Bazel command (default: bazel).

Exits 0 when every test's timeout holds its deadline, 1 when a test's does not, 2 on a usage error,
a failed query, an unreadable deadline, or an answer in which no test carries a deadline (UNKNOWN:
nothing was compared).
"""

import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).absolute().parents[2] / "bazel"))
from bazel_patterns import QueryFailed, RuleGraph  # noqa: E402

# Bazel's timeout categories, shortest first, with the seconds .bazelrc's --test_timeout gives each.
TIMEOUT_SECONDS = {"short": 60, "moderate": 300, "long": 900, "eternal": 4200}
SIZE_TIMEOUTS = {"small": "short", "medium": "moderate", "large": "long", "enormous": "eternal"}
DEADLINE_TAG = "deadline:"
# The tag of a macro fixture whose deadline is longer than its timeout on purpose.
CUT_TAG = "deadline-cut"


class Unreadable(Exception):
    pass


def given(graph, name, attribute):
    """The value the rule sets for a scalar attribute, None where it sets none."""
    held = graph.rules[name].attrs.get(attribute)
    if held is None or not held.get("explicitlySpecified", False):
        return None
    return held.get("stringValue")


def timeout_of(graph, name):
    """The timeout category Bazel runs the test under."""
    timeout = given(graph, name, "timeout") or SIZE_TIMEOUTS.get(given(graph, name, "size") or "medium")
    if timeout not in TIMEOUT_SECONDS:
        raise Unreadable(f"{name} runs under the timeout {timeout!r}, none of {', '.join(TIMEOUT_SECONDS)}")
    return timeout


def deadline_of(graph, name):
    """The seconds of the test's deadline tag, None for a test with none."""
    values = [tag[len(DEADLINE_TAG):] for tag in graph.values(name, "tags") if tag.startswith(DEADLINE_TAG)]
    if not values:
        return None
    if len(values) > 1 or not values[0].isdigit() or int(values[0]) <= 0:
        raise Unreadable(f"{name} carries the deadline tags {', '.join(DEADLINE_TAG + v for v in values)}, "
                         "not one deadline of whole seconds above 0")
    return int(values[0])


def holding(deadline):
    """The shortest category whose seconds hold the deadline, None where none does."""
    return next((category for category, seconds in TIMEOUT_SECONDS.items() if seconds >= deadline), None)


def main(argv):
    if argv and not (len(argv) == 2 and argv[0] == "--rules"):
        print("usage: deadline_timeouts.py [--rules FILE]", file=sys.stderr)
        return 2
    try:
        graph = RuleGraph.load(argv[1] if argv else None)
    except QueryFailed as error:
        print(f"::error::deadline_timeouts.py: bazel query {RuleGraph.QUERY} failed, so no test's timeout was "
              f"compared with its deadline: {error.reason}", file=sys.stderr)
        return 2
    checked = faults = cut = 0
    try:
        for name in sorted(graph.tests()):
            deadline = deadline_of(graph, name)
            if deadline is None:
                continue
            if CUT_TAG in graph.values(name, "tags"):
                cut += 1
                continue
            checked += 1
            timeout = timeout_of(graph, name)
            if deadline <= TIMEOUT_SECONDS[timeout]:
                continue
            faults += 1
            needed = holding(deadline)
            fix = (f'give it timeout = "{needed}" with the reason on that line, or a shorter deadline' if needed
                   else f"no category holds it: give it a deadline of at most {TIMEOUT_SECONDS['eternal']} s")
            print(f"::error::{name}: its deadline of {deadline} s is longer than its timeout {timeout} "
                  f"({TIMEOUT_SECONDS[timeout]} s), so Bazel ends it before its deadline: {fix}")
    except Unreadable as failure:
        print(f"::error::deadline_timeouts.py: {failure}", file=sys.stderr)
        return 2
    skipped = f"; {cut} {CUT_TAG} fixture(s) not read" if cut else ""
    if not checked:
        print(f"::error::deadline_timeouts.py: UNKNOWN: no test of the {len(graph.rules)} rules in the answer "
              f"carries a {DEADLINE_TAG}<seconds> tag{skipped}, so no deadline was compared", file=sys.stderr)
        return 2
    if faults:
        print(f"deadline_timeouts.py: {faults} of the {checked} tests with a deadline run under a timeout "
              f"shorter than it{skipped}")
        return 1
    print(f"deadline_timeouts.py: each of the {checked} tests with a deadline runs under a timeout that holds "
          f"it{skipped}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
