#!/usr/bin/env python3
"""deadline_timeouts.py [--rules FILE] [--ci-leg FILE]: fail when a test's deadline is longer than
the timeout it runs under.

A test given a deadline (bazel/sh/defs.bzl, deadline_test) carries the tag deadline:<seconds>, the
deadline its BUILD call declares. Bazel ends every test at its timeout's seconds, so a test whose
deadline is longer than those seconds runs under the timeout and never reaches its deadline: the
deadline that the BUILD call shows the reader, and that a Go test's waits budget from through
t.Deadline(), is not the bound it runs under. The check reads each test's timeout as Bazel applies
it: its `timeout` where its rule sets one, else the one its `size` implies, else Bazel's default
(moderate, as a medium test). The test macros give each test they write the timeout it runs under,
so the timeout a macro picks (go_vet_darwin's long) and the one a go_test_part takes from its base
count as Bazel sees them, not as the BUILD call spells them.

The seconds of each category are .bazelrc's --test_timeout (60, 300, 900, 4200). A target that
.github/scripts/ci-leg.sh's prepare step builds with a `bazel test --test_timeout=<seconds>` of its
own (build_image: the shared images) runs under those seconds, one value for every category, so the
check holds its deadline to them instead; --ci-leg names the script (default: this checkout's).
When the checkout has no ci-leg.sh, the check reads the pinned category seconds from
.github/workflows/ci.yaml. Each deadline must fit every list the workflow pins.

A test that bazel/sh/deadline.sh runs (the src of a deadline_test's sh_test, the executable of a
timed_service_test: bazel/sh/defs.bzl) also runs under the seconds the macro gives deadline.sh as its
first arg, and the check holds its deadline to them as well, a shared image's too: the step's
--test_timeout bounds Bazel, not deadline.sh. A macro that cuts a deadline to its timeout's seconds
gives deadline.sh those, so a shared image whose timeout is shorter than its deadline fails although
its step's flag holds it.

A test fails by label, naming its deadline and what bounds it. A test with more than one deadline
tag, or one that is no whole number, is unreadable, and so is a deadline.sh first arg that is no
whole number, a ci-leg.sh that builds no image with such a flag, or a replacement workflow with
no readable pin. The tests in CUT_FIXTURES declare a longer deadline on purpose to check that
the macros cut it to the timeout. The check reads no other exemption.

The tests are every rule whose class ends in _test, a manual one too, read from the one answer every
graph check reads (bazel_patterns.RuleGraph.load): under graph-checks.sh, whose --rules FILE names
the file the checks share, it reads the answer an earlier check wrote, and asks Bazel only where none
did. Run by itself, it asks Bazel. BAZEL names the Bazel command (default: bazel).

Exits 0 when every test's timeout holds its deadline, 1 when a test's does not, 2 on a usage error,
a failed query, an unreadable deadline or timeout source, or an answer in which no test carries
a deadline (UNKNOWN: nothing was compared).
"""

import sys
from pathlib import Path

REPO = Path(__file__).absolute().parents[2]
sys.path.insert(0, str(REPO / "bazel"))
from bazel_patterns import QueryFailed, RuleGraph
from size_ratchet import (
    CI_WORKFLOW,
    TIMEOUTS,
    image_test_timeouts,
    shell_lines,
    timeout_pins,
)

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
CI_LEG = REPO / ".github/scripts/ci-leg.sh"
USAGE = "usage: deadline_timeouts.py [--rules FILE] [--ci-leg FILE]"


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


def invocation_seconds(path):
    """{label: seconds} of each image target ci-leg.sh runs with its own --test_timeout, read as
    size_ratchet.image_test_timeouts reads them; a flag that reader refuses is unreadable."""
    try:
        found = image_test_timeouts(path)
    except OSError as error:
        raise Unreadable(f"cannot read {path}, which says the --test_timeout of each image step: {error}") from None
    except ValueError as error:
        raise Unreadable(str(error)) from None
    if not found:
        raise Unreadable(f"{path} builds no image with one --test_timeout value, so no image step's bound was read")
    return found


def workflow_seconds():
    path = REPO / CI_WORKFLOW
    try:
        pins = timeout_pins(CI_WORKFLOW, shell_lines(path.read_text()))
    except (OSError, ValueError) as error:
        raise Unreadable(str(error)) from None
    if not pins:
        raise Unreadable(f"{CI_WORKFLOW}: no pinned --test_timeout list")
    return dict(zip(TIMEOUTS, map(min, zip(*pins))))


def timeout_fix(deadline, caps):
    """How a test whose timeout is shorter than its deadline comes to hold it."""
    needed = next((category for category, cap in caps.items() if cap >= deadline), None)
    return (f'give it timeout = "{needed}" with the reason on that line, or a shorter deadline' if needed
            else f"no category holds it: give it a deadline of at most {caps['eternal']} s")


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
    options = {"--rules": None, "--ci-leg": None}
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
    checked = faults = cut = wrapped = 0
    try:
        if options["--ci-leg"] is not None or CI_LEG.exists():
            steps = invocation_seconds(Path(options["--ci-leg"] or CI_LEG))
            caps = TIMEOUT_SECONDS
        else:
            steps = {}
            caps = workflow_seconds()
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
            if name in steps:
                if deadline > steps[name]:
                    faults += 1
                    print(f"::error::{name}: its deadline of {deadline} s is longer than the --test_timeout={steps[name]} "
                          "its image step in ci-leg.sh runs it under: shorten the deadline")
                    continue
            elif deadline > caps[timeout]:
                faults += 1
                print(f"::error::{name}: its deadline of {deadline} s is longer than its timeout {timeout} "
                      f"({caps[timeout]} s), so Bazel ends it before its deadline: {timeout_fix(deadline, caps)}")
                continue
            if runner is None or deadline <= runner:
                continue
            faults += 1
            # A macro that cuts a deadline to its timeout's seconds gave deadline.sh those; otherwise the
            # BUILD call gave deadline.sh seconds of its own.
            fix = (timeout_fix(deadline, caps) if deadline > caps[timeout]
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
