"""Each test target runs on main, or a row of EXCEPTIONS says why it does not.

.github/workflows/main-cache.yaml divides every target among its parts and gives each part every test
size. Two things keep a test out of that run: the tag manual, which the parts' --test_tag_filters
leaves out, and a target_compatible_with that the run's machines (MAIN_PLATFORM) do not meet, for
which Bazel skips the test. Nothing in the run's result shows such a test. So check(), which
bazel/test-inventory.sh runs, refuses a test that is left out and has no row, and a row whose target
is no test or runs on main. A row holds a label, a tab and the reason. A label that ends in _<n> is the
row of every test whose name has a number there, for a test that a macro splits into numbered shares.

A test tagged ci-inner or ci-service-inner needs no row: another test runs it, which the inventory
checks. main_cache_parts_test.py holds the workflow to every size and to no other tag filter.
"""

import re
from pathlib import Path

EXCEPTIONS = Path("bazel/main-run-exceptions.tsv")
MAIN_PLATFORM = {"@platforms//os:linux", "@platforms//cpu:x86_64"}
RUN_BY_ANOTHER_TEST = {"ci-inner", "ci-service-inner"}
NUMBER = re.compile(r"(?<=_)\d+$")


def left_out(graph, name):
    """Why main's run does not run the test, or None."""
    if "manual" in graph.values(name, "tags"):
        return "it has the tag manual"
    needs = {f"@{label.lstrip('@')}" for label in graph.values(name, "target_compatible_with")} - MAIN_PLATFORM
    return f"it needs {', '.join(sorted(needs))}" if needs else None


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


def check(graph):
    """The problems of the graph's tests against the rows of EXCEPTIONS in the current directory. A tree without the
    file, such as a change base older than it, has no rows."""
    rows, problems = read_rows(EXCEPTIONS.read_text() if EXCEPTIONS.is_file() else "")
    out = {name: why for name in graph.tests() if not RUN_BY_ANOTHER_TEST & set(graph.values(name, "tags"))
           if (why := left_out(graph, name))}
    used = {name: {name, NUMBER.sub("<n>", name)} & rows.keys() for name in out}
    problems += [f"{name}: the run of main leaves this test out: {out[name]}. Make it a test that main runs, or give "
                 f"{EXCEPTIONS} a row with the reason" for name in sorted(out) if not used[name]]
    problems += [f"{EXCEPTIONS}: {name} is no test that the run of main leaves out: remove its row"
                 for name in sorted(rows.keys() - set().union(*used.values()))]
    return problems
