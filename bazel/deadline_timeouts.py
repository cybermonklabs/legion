#!/usr/bin/env python3
"""Fail when a Bazel test's declared deadline exceeds its timeout or deadline wrapper.

Reads the evaluated rule graph, including manual test fixtures. CI uses the four timeout
categories in .bazelrc. The only excluded target deliberately tests deadline clipping.
Exit 2 means unreadable input or a graph with no deadlines, not a passing comparison.
"""

import sys
from pathlib import Path

REPO = Path(__file__).absolute().parents[1]
sys.path.insert(0, str(REPO / "bazel"))
from bazel_patterns import QueryFailed, RuleGraph  # noqa: E402

# Bazel's timeout categories, shortest first, with the seconds .bazelrc's --test_timeout gives each.
TIMEOUT_SECONDS = {"short": 60, "moderate": 300, "long": 900, "eternal": 4200}
SIZE_TIMEOUTS = {"small": "short", "medium": "moderate", "large": "long", "enormous": "eternal"}
DEADLINE_TAG = "deadline:"
# The macro fixtures whose deadline is longer than their timeout on purpose: each holds that the
# macros cut such a deadline to the timeout's seconds (bazel/go/testdata/wrapped/contract.bzl).
CUT_FIXTURES = frozenset({"//bazel/go/testdata/wrapped:cut_deadline_test"})
# What runs a test under its deadline: the src of a deadline_test's sh_test, and the executable of a
# timed_service_test, which names it in no srcs. Its first arg is the seconds it runs the test under.
DEADLINE_RUNNER = "//bazel/sh:deadline.sh"
TIMED_SERVICE = "timed_service_test"
USAGE = "usage: deadline_timeouts.py [--rules FILE]"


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
    return next((category for category, seconds in TIMEOUT_SECONDS.items() if seconds >= deadline), None)


def timeout_fix(deadline):
    """How a test whose timeout is shorter than its deadline comes to hold it."""
    needed = holding(deadline)
    return (f'give it timeout = "{needed}" with the reason on that line, or a shorter deadline' if needed
            else f"no category holds it: give it a deadline of at most {TIMEOUT_SECONDS['eternal']} s")


def runner_seconds(graph, name):
    """The seconds deadline.sh runs the test under, its first arg, where deadline.sh runs it (its sh_test's
    one src, or the executable of a timed_service_test); None for a test it does not run."""
    if graph.rules[name].kind != TIMED_SERVICE and graph.values(name, "srcs") != (DEADLINE_RUNNER,):
        return None
    args = graph.values(name, "args")
    if not args or not args[0].isdigit() or int(args[0]) <= 0:
        first = repr(args[0]) if args else "(none)"
        raise Unreadable(f"{name} runs under {DEADLINE_RUNNER}, whose first arg {first} is no deadline of whole "
                         "seconds above 0")
    return int(args[0])


def main(argv):
    options = {"--rules": None}
    if len(argv) % 2 or any(flag not in options for flag in argv[::2]):
        print(USAGE, file=sys.stderr)
        return 2
    options.update(zip(argv[::2], argv[1::2]))
    try:
        graph = RuleGraph.load(options["--rules"])
    except QueryFailed as error:
        print(f"::error::deadline_timeouts.py: bazel query {RuleGraph.QUERY} failed, so no test's timeout was "
              f"compared with its deadline: {error.reason}", file=sys.stderr)
        return 2
    return check(graph)


def check(graph):
    checked = faults = cut = wrapped = 0
    try:
        for name in sorted(graph.tests()):
            deadline = deadline_of(graph, name)
            if deadline is None:
                continue
            if name in CUT_FIXTURES:
                cut += 1
                continue
            checked += 1
            timeout = timeout_of(graph, name)
            runner = runner_seconds(graph, name)
            wrapped += runner is not None
            if deadline > TIMEOUT_SECONDS[timeout]:
                faults += 1
                print(f"::error::{name}: its deadline of {deadline} s is longer than its timeout {timeout} "
                      f"({TIMEOUT_SECONDS[timeout]} s), so Bazel ends it before its deadline: {timeout_fix(deadline)}")
                continue
            if runner is None or deadline <= runner:
                continue
            faults += 1
            # A macro that cuts a deadline to its timeout's seconds gave deadline.sh those; otherwise the
            # BUILD call gave deadline.sh seconds of its own.
            fix = (timeout_fix(deadline) if deadline > TIMEOUT_SECONDS[timeout]
                   else "give deadline.sh the deadline as its first arg, or a shorter deadline")
            print(f"::error::{name}: its deadline of {deadline} s is longer than the {runner} s deadline.sh runs it "
                  f"under (its first arg), so deadline.sh ends it before its deadline: {fix}")
    except Unreadable as failure:
        print(f"::error::deadline_timeouts.py: {failure}", file=sys.stderr)
        return 2
    skipped = f"; {cut} cut fixture(s) not read" if cut else ""
    if not checked:
        print(f"::error::deadline_timeouts.py: UNKNOWN: no test of the {len(graph.rules)} rules in the answer "
              f"carries a {DEADLINE_TAG}<seconds> tag{skipped}, so no deadline was compared", file=sys.stderr)
        return 2
    ran = f"; deadline.sh runs {wrapped} of the {checked}"
    if faults:
        print(f"deadline_timeouts.py: {faults} of the {checked} tests with a deadline run under a timeout "
              f"shorter than it{skipped}{ran}")
        return 1
    print(f"deadline_timeouts.py: each of the {checked} tests with a deadline runs under a timeout that holds "
          f"it{skipped}{ran}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
