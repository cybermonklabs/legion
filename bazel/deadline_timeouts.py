#!/usr/bin/env python3
"""Compare the supplied rule graph's test deadlines with CI and wrapper timeouts.

The Bazel limit is the shortest applicable pin for the timeout category:
the category the rule sets, the one its size implies, or Bazel's moderate
default. A deadline must also fit deadline.sh's first argument if it wraps
the test. Only the named macro fixture intentionally declares a deadline
that its timeout cuts.

With --rules FILE, use that query answer; otherwise query Bazel. Exit 1 for
a deadline that exceeds its limit, or 2 if the check cannot judge the input.
"""

import sys
from pathlib import Path

REPO = Path(__file__).absolute().parents[1]
sys.path.insert(0, str(REPO / "bazel"))
from bazel_patterns import QueryFailed, RuleGraph  # noqa: E402
from size_ratchet import (  # noqa: E402
    CI_WORKFLOW,
    RC,
    SIZE_TIMEOUT,
    TIMEOUTS,
    limits,
    timeout_caps,
    workflow_timeout_pins,
)

DEADLINE_TAG = "deadline:"
CUT_FIXTURES = frozenset({"//bazel/go/testdata/wrapped:cut_deadline_test"})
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
    timeout = given(graph, name, "timeout") or SIZE_TIMEOUT.get(given(graph, name, "size") or "medium")
    if timeout not in TIMEOUTS:
        raise Unreadable(f"{name} runs under the timeout {timeout!r}, none of {', '.join(TIMEOUTS)}")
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


def timeout_fix(deadline, caps):
    """How a test whose timeout is shorter than its deadline comes to hold it."""
    needed = next((category for category, cap in caps.items() if cap >= deadline), None)
    return (f'give it timeout = "{needed}" with the reason on that line, or a shorter deadline' if needed
            else f"no category holds it: give it a deadline of at most {max(caps.values())} s")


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
    if argv and (len(argv) != 2 or argv[0] != "--rules"):
        print(USAGE, file=sys.stderr)
        return 2
    try:
        graph = RuleGraph.load(argv[1] if argv else None)
    except QueryFailed as error:
        print(f"::error::deadline_timeouts.py: bazel query {RuleGraph.QUERY} failed, so no test's timeout was "
              f"compared with its deadline: {error.reason}", file=sys.stderr)
        return 2
    return check(graph)


def check(graph):
    checked = faults = cut = wrapped = 0
    try:
        caps = timeout_caps(limits(REPO / RC, required=False), workflow_timeout_pins(REPO / CI_WORKFLOW))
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
            if deadline > caps[timeout]:
                faults += 1
                print(f"::error::{name}: its deadline of {deadline} s is longer than its timeout {timeout} "
                      f"({caps[timeout]} s), so Bazel ends it before its deadline: {timeout_fix(deadline, caps)}")
                continue
            if runner is None or deadline <= runner:
                continue
            faults += 1
            print(f"::error::{name}: its deadline of {deadline} s is longer than the {runner} s deadline.sh runs it "
                  "under (its first arg), so deadline.sh ends it before its deadline: give deadline.sh the deadline "
                  "as its first arg, or a shorter deadline")
    except (OSError, ValueError, Unreadable) as failure:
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
