"""Hold each limit of a test over every small change of a split test's names. No Bazel process runs.

A change is a pair of trees. Each has no part, or the first part under the name <name>, <name>_shard_1 or both, with up
to two more parts. Where no test has the name <name>, it can be the suite of the parts.
"""

import contextlib
import io
import itertools
import json
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from typing import NamedTuple
from unittest import mock

import slow_tests
from bazel_patterns import RuleGraph
from casecap import graph as case_graph
from casecap import stale

NAME = "//pkg:x_test"
PARTS = [f"{NAME}_shard_{number}" for number in (1, 2, 3)]
FIRST = PARTS[0]
OTHER = "//pkg:other_test"
NEW = "//pkg:new_test"
RC = "test:ci --test_timeout=60,300,900,4200\n"
MEDIUM = {"size": "medium", "timeout": "moderate"}
CASE = ["TestOld"]


class Tree(NamedTuple):
    tests: tuple
    suite: bool = False

    def __str__(self):
        return " ".join(test.removeprefix("//pkg:") for test in self.tests) + (" and their suite" if self.suite else "") or "no test"


TREES = [Tree(()), *(Tree((*first, *PARTS[1:count]), suite)
                     for first in ((NAME,), (FIRST,), (NAME, FIRST)) for count in (1, 2, 3)
                     for suite in ((False, True) if first == (FIRST,) else (False,)))]


def source(test, base, head):
    """The test of base whose limits hold for test, or None for a new one: itself, or else the first part's other name.
    Where a tree has tests of both names, they are two tests."""
    if test in base.tests:
        return test
    other = {NAME: FIRST, FIRST: NAME}.get(test)
    return other if other in base.tests and other not in head.tests else None


def rule(label, *, size="small", timeout="short", deadline=None, shards=1, fragment=None):
    checker = "//bazel/casecap:check"
    tags = ["go-case-cap", *([f"deadline:{deadline}"] if deadline else [])]
    lists = {"srcs": ["//bazel/go:wrapper.sh"], "data": [checker, *([fragment] if fragment else [])], "tags": tags}
    env = {"LEGION_CASE_CAP_TARGET": label, "LEGION_CASE_CAPS": f"$(rlocationpath {fragment})" if fragment else "default",
           "LEGION_CASE_CAP_CHECK": f"$(rlocationpath {checker})"}
    return json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": "sh_test", "ruleInput": lists["data"], "attribute": [
        {"name": "size", "stringValue": size}, {"name": "timeout", "stringValue": timeout},
        {"name": "shard_count", "intValue": shards},
        *({"name": name, "stringListValue": value} for name, value in lists.items()),
        {"name": "env", "stringDictValue": [{"key": key, "value": value} for key, value in env.items()]},
    ]}})


def rules(tree, **tests):
    """The rule graph of tree. tests gives what rule() takes for a test by its label."""
    suite = {"type": "RULE", "rule": {"name": NAME, "ruleClass": "test_suite", "attribute": [
        {"name": "tags", "stringListValue": ["manual", "part-of:x_test"]}]}}
    return RuleGraph([*([json.dumps(suite)] if tree.suite else []), rule(OTHER, **tests.get(OTHER, {})),
                      *(rule(test, **tests.get(test, {})) for test in (*tree.tests, *(tests.keys() & {NEW})))])


class Texts:
    def __init__(self, name, rows):
        self.name, self.files = name, {".bazelrc": RC, slow_tests.EXCEPTIONS: rows}

    def read(self, path):
        return self.files.get(path)

    def paths(self):
        return list(self.files)


class EveryChangeOfASplitTestsNames(unittest.TestCase):
    def each(self, holds):
        """Call holds(base, head) for each pair of trees: it gives each limit that the change does not keep."""
        wrong = [f"from {base} to {head}: {problem}" for base, head in itertools.product(TREES, TREES)
                 for problem in holds(base, head)]
        self.assertEqual([], wrong[:20], f"{len(wrong)} in all")

    def test_no_test_takes_more_time(self):
        seconds = dict(zip([NAME, *PARTS], (30, 40, 50, 55)))

        def check(head, old, row=""):
            with contextlib.redirect_stdout(io.StringIO()):
                return slow_tests.check(head, old, Texts("tree", row), Texts("base", ""))

        def above_a_minute(base, head, sources):
            """A test keeps a limit above 60 s, and neither a second test nor a new one gets that limit too."""
            kept, old = dict.fromkeys(sources, MEDIUM), rules(base, **dict.fromkeys(base.tests, MEDIUM))
            problems = check(rules(head, **kept), old)
            if len(set(sources.values())) < len(sources):
                if not problems:
                    yield f"{' and '.join(sources)} pass above 60 s, where the base has {' and '.join(base.tests)}"
                return
            yield from (f"refused above 60 s, as at the base: {problem}" for problem in problems)
            for taken in {*sources, *sources.values()}:
                row = f"{NEW}\t{slow_tests.TARGET}\t-\tmoved from {taken}\n"
                if not check(rules(head, **kept, **{NEW: MEDIUM}), old, row):
                    yield f"{NEW} passes above 60 s with the limit of {taken}, which this change keeps"

        def holds(base, head):
            old = rules(base, **{OTHER: MEDIUM}, **{test: {"deadline": seconds[test]} for test in base.tests})
            sources = {test: found for test in head.tests if (found := source(test, base, head))}
            kept = {test: {"deadline": seconds[sources[test]] if test in sources else 60} for test in head.tests}
            for problem in check(rules(head, **kept), old):
                yield f"refused with the limits of the base: {problem}"
            yield from above_a_minute(base, head, sources)
            for test, found in sources.items():
                row = f"{test}\t{slow_tests.TARGET}\t-\tmoved from {OTHER}\n"
                for raised, rows in (({"deadline": seconds[found] + 1}, ""), (MEDIUM, row), (kept[test] | {"shards": 2}, "")):
                    problems = check(rules(head, **kept | {test: raised}), old, rows)
                    if not problems:
                        yield f"{test} passes with {raised}, above {found} at the base"
                    elif not any(problem.startswith(f"{test}: ") for problem in problems):
                        yield f"no refusal of {test} with {raised} names it: {problems}"

        self.each(holds)

    def test_no_case_takes_more_time(self):
        def check(base, head, cap, limits):
            """The problems of head with limits, {the label of a row: its seconds}, where the base has cap seconds."""
            for side, listed in ((root, limits), (files, {NAME: cap})):
                path = side / case_graph.EXCEPTIONS
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text("".join(f"{label}\tgo\t{case_graph.compact(CASE)}\t{seconds}\t-\n" for label, seconds in listed.items()))
            fragments = {label: f"{case_graph.FRAGMENT_LABEL}{label.removeprefix('//').replace(':', '/')}.tsv" for label in limits}
            for label, fragment in fragments.items():
                path = Path(case_graph.path_of(fragment))
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(f"{case_graph.compact(CASE)}\t{limits[label]}\n")
            problems = []
            graph = rules(head, **{test: {"fragment": fragments.get(NAME)} for test in head.tests})
            with mock.patch.object(stale, "check_go"):
                case_graph.check(graph, root, dict.fromkeys(graph.tests(), 120), "base", files, problems, [],
                                 changes={str(case_graph.EXCEPTIONS): None}, base_tests={OTHER, *base.tests})
            return problems

        def holds(base, head):
            if not base.tests or not head.tests:
                return
            for cap in (20, 90):
                yield from (f"refused with the limits of the base: {problem}" for problem in check(base, head, cap, {NAME: cap}))
                if not check(base, head, cap, {NAME: cap + 1}):
                    yield f"a case passes above the {cap} s of the base"
            if not check(base, head, 20, {}):
                yield "a case of 20 s passes with no limit"

        with TemporaryDirectory() as temp, contextlib.chdir(temp), contextlib.redirect_stdout(io.StringIO()):
            root, files = Path(), Path("base")
            (files / case_graph.CHECK_PATH).parent.mkdir(parents=True)
            (files / case_graph.CHECK_PATH).write_text("")
            self.each(holds)


if __name__ == "__main__":
    unittest.main()
