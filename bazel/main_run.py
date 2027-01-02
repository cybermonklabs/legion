"""Each test target runs on main, or a row of EXCEPTIONS says why it does not.

.github/workflows/main-cache.yaml divides every target among its parts and gives each part every test
size. Two things keep a test out of that run: the tag manual, which the parts' --test_tag_filters
leaves out, and a target_compatible_with that the run's machines (MAIN_PLATFORM) do not meet, for
which Bazel skips the test. Nothing in the run's result shows such a test. So check(), which
bazel/test-inventory.sh runs, refuses a test that is left out and has no row, and a row whose target
is no test or runs on main. A row holds a label, a tab and the reason. A label that ends in _<n> is the
row of every test whose name has a number there, for a test that a macro splits into numbered shares.

Bazel also skips a test when something that it depends on does not fit the machine, and only Bazel's own
run tells which. So the step "Build and test" runs this file on Bazel's event files, and it refuses each
test that Bazel skipped and that has no row.

Usage: main_run.py EVENTS...

A test tagged ci-inner or ci-service-inner needs no row, because another test runs it. The inventory
checks that a test holds each ci-inner test, and check() that a service wrapper which a test runs names
each target tagged ci-service-inner. main_cache_parts_test.py holds the workflow to every size and to no
other tag filter.
"""

import json
import re
import sys
from pathlib import Path

EXCEPTIONS = Path("bazel/main-run-exceptions.tsv")
MAIN_PLATFORM = {"@platforms//os:linux", "@platforms//cpu:x86_64"}
SERVICE_INNER = "ci-service-inner"
RUN_BY_ANOTHER_TEST = {"ci-inner", SERVICE_INNER}
# The attribute in which each kind of service wrapper names what it runs.
SERVICE_WRAPPERS = {"service_test": "test", "service_test_binary": "test", "timed_service_test": "service"}
NUMBER = re.compile(r"(?<=_)\d+$")


def left_out(graph, name):
    """Why main's run does not run the test, or None."""
    if "manual" in graph.values(name, "tags"):
        return "it has the tag manual"
    needs = {f"@{label.lstrip('@')}" for label in graph.values(name, "target_compatible_with")} - MAIN_PLATFORM
    return f"it needs {', '.join(sorted(needs))}" if needs else None


def run_by_wrappers(graph):
    """What the service wrappers run, from each wrapper that is a test of its own and through the wrappers it runs."""
    walk = [name for name in graph.tests() if SERVICE_INNER not in graph.values(name, "tags")]
    run = set()
    while walk:
        name = walk.pop()
        if name in graph.rules and (attribute := SERVICE_WRAPPERS.get(graph.rules[name].kind)):
            inners = set(graph.values(name, attribute)) - run
            run |= inners
            walk += inners
    return run


def read_rows(text):
    """Each row's reason by its label, and a problem for each line that is no row."""
    rows, problems = {}, []
    for number, line in enumerate(text.splitlines(), 1):
        if not line or line.startswith("#"):
            continue
        label, _, reason = line.partition("\t")
        if not label.startswith("//") or not reason.strip():
            problems.append(f"{EXCEPTIONS}:{number}: a row is a label, a tab and the reason")
        elif label in rows:
            problems.append(f"{EXCEPTIONS}:{number}: {label} has two rows")
        else:
            rows[label] = reason
    return rows, problems


def rows_of(name, rows):
    """The labels of the rows that stand for the test."""
    return {name, NUMBER.sub("<n>", name)} & rows.keys()


def check(graph):
    """The problems of the graph's tests against the rows of EXCEPTIONS in the current directory. A tree without the
    file, such as a change base older than it, has no rows."""
    rows, problems = read_rows(EXCEPTIONS.read_text() if EXCEPTIONS.is_file() else "")
    out = {name: why for name in graph.tests() if not RUN_BY_ANOTHER_TEST & set(graph.values(name, "tags"))
           if (why := left_out(graph, name))}
    used = {name: rows_of(name, rows) for name in out}
    problems += [f"{name}: the run of main leaves this test out: {out[name]}. Make it a test that main runs, or give "
                 f"{EXCEPTIONS} a row with the reason" for name in sorted(out) if not used[name]]
    problems += [f"{EXCEPTIONS}: {name} is no test that the run of main leaves out: remove its row"
                 for name in sorted(rows.keys() - set().union(*used.values()))]
    inners = {name for name in graph.rules if SERVICE_INNER in graph.values(name, "tags")}
    problems += [f"{name}: it has the tag {SERVICE_INNER}, but no service wrapper that a test runs names it, so nothing "
                 "runs it: name it in one, or drop the tag" for name in sorted(inners - run_by_wrappers(graph))]
    return problems


def skipped(events):
    """The tests that Bazel skipped, from the lines of its event file."""
    tests, targets = set(), set()
    for line in events:
        if '"testSize"' in line or '"SKIPPED"' in line:
            event = json.loads(line)
            (kind, identity), = event["id"].items()
            if kind == "targetConfigured" and event.get("configured", {}).get("testSize"):
                tests.add(identity["label"])
            if kind == "targetCompleted" and event.get("aborted", {}).get("reason") == "SKIPPED":
                targets.add(identity["label"])
    return tests & targets


def main(paths):
    rows, _ = read_rows(EXCEPTIONS.read_text())
    tests = set()
    for path in paths:
        with open(path) as events:
            tests |= skipped(events)
    left = sorted(name for name in tests if not rows_of(name, rows))
    for name in left:
        print(f"::error::{name}: Bazel skipped this test, because this machine cannot run it or something that it depends on. "
              "Make it a test that this machine runs, or give the test its own target_compatible_with and a row in "
              f"{EXCEPTIONS}", file=sys.stderr)
    return 1 if left else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
