"""Hold each test limit over every small change of a split test's names. No Bazel process runs.

A change is a pair of trees. Each has any of the tests <name>, <name>_shard_1, <name>_shard_2 and <name>_shard_3,
and can have a suite of any of the parts as <name>.
"""

import contextlib
import io
import itertools
import json
import os
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from typing import NamedTuple
from unittest import mock

import size_ratchet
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
WORKFLOW = ".github/workflows/ci.yaml"
BUILD = "jobs:\n  ci:\n    steps:\n      - run: bazel test --config=ci //pkg:all\n"
CASE = ["TestOld"]


class Tree(NamedTuple):
    tests: tuple
    suite: tuple = ()

    def named(self, test):
        """The name of test where the first part of a split test has the name <name>."""
        split = len(self.suite) > 1 and self.suite == tuple(PARTS[:len(self.suite)]) == self.tests
        return NAME if split and test == FIRST else test

    def owner(self, test):
        """The label of test's case rows."""
        return NAME if test in PARTS and NAME in map(self.named, self.tests) else test

    def source(self, test, base):
        """The test of base whose limits hold for test, or None: itself, or else the test of the same name."""
        if test in base.tests:
            return test
        return next((old for old in base.tests if base.named(old) == self.named(test)), None)

    def __str__(self):
        short = " ".join(test.removeprefix("//pkg:") for test in self.tests) or "no test"
        return short + (f" and a suite of {len(self.suite)}: {' '.join(part[-1] for part in self.suite)}"
                        if self.suite else "")


def subsets(labels, least=0):
    return itertools.chain.from_iterable(itertools.combinations(labels, size) for size in range(least, len(labels) + 1))


TREES = [*(Tree(tests) for tests in subsets([NAME, *PARTS])),
         *(Tree(tests, suite) for tests in subsets(PARTS, 1) for suite in subsets(tests, 1))]


def rule(label, *, size="small", timeout="short", deadline=None, fragment=None):
    checker = "//bazel/casecap:check"
    tags = ["go-case-cap", *([f"deadline:{deadline}"] if deadline else [])]
    caps = f"$(rlocationpath {fragment})" if fragment else "default"
    lists = {"srcs": ["//bazel/go:wrapper.sh"], "data": [checker, *([fragment] if fragment else [])], "tags": tags}
    env = {"LEGION_CASE_CAP_TARGET": label, "LEGION_CASE_CAPS": caps}
    return json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": "sh_test", "ruleInput": lists["data"], "attribute": [
        {"name": "size", "stringValue": size}, {"name": "timeout", "stringValue": timeout},
        *({"name": name, "stringListValue": value} for name, value in lists.items()),
        {"name": "env", "stringDictValue": [{"key": key, "value": value} for key, value in env.items()]},
    ]}})


def rules(tree, **tests):
    """The rule graph of tree. tests gives what rule() takes for a test by its label."""
    suite = [json.dumps({"type": "RULE", "rule": {"name": NAME, "ruleClass": "test_suite", "ruleInput": list(tree.suite)}})]
    return RuleGraph([*(suite if tree.suite else []), rule(OTHER, **tests.get(OTHER, {})),
                      *(rule(test, **tests.get(test, {})) for test in (*tree.tests, *(tests.keys() & {NEW})))])


class Texts:
    def __init__(self, name, files):
        self.name, self.files = name, {".bazelrc": RC, **files}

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
        listed = Texts("base", {slow_tests.EXCEPTIONS: ""})

        def judge(graph, old, row=""):
            with contextlib.redirect_stdout(io.StringIO()):
                return slow_tests.check(graph, old, Texts("tree", {slow_tests.EXCEPTIONS: row}), listed)

        def check(head, base, graph, row=""):
            return judge(graph, rules(base, **{OTHER: {"size": "medium", "timeout": "moderate"}},
                                      **{test: {"deadline": seconds[test]} for test in base.tests}), row)

        def holds_above_a_minute(base, head):
            """A test keeps a limit above 60 s, and neither a second test nor a new one gets that limit too."""
            medium = {"size": "medium", "timeout": "moderate"}
            old = rules(base, **{test: medium for test in base.tests})
            sources = {test: source for test in head.tests if (source := head.source(test, base))}
            problems = judge(rules(head, **{test: medium for test in sources}), old)
            if len(set(sources.values())) < len(sources):
                if not problems:
                    yield f"{' and '.join(sources)} pass above 60 s, where the base has {' and '.join(base.tests)}"
                return
            for problem in problems:
                yield f"refused above 60 s, as at the base: {problem}"
            for source in {label for test, old_test in sources.items() for label in (test, old_test, base.named(old_test))}:
                row = f"{NEW}\t{slow_tests.TARGET}\t-\tmoved from {source}\n"
                if not judge(rules(head, **{test: medium for test in sources}, **{NEW: medium}), old, row):
                    yield f"{NEW} passes above 60 s with the limit of {source}, which this change keeps"

        def holds(base, head):
            kept = {test: {"deadline": seconds[source] if (source := head.source(test, base)) else 60}
                    for test in head.tests}
            for problem in check(head, base, rules(head, **kept)):
                yield f"refused with the limits of the base: {problem}"
            yield from holds_above_a_minute(base, head)
            for test in head.tests:
                if (source := head.source(test, base)) is None:
                    continue
                for raised, row in (({"deadline": seconds[source] + 1}, ""), (
                    {"size": "medium", "timeout": "moderate"},
                    f"{head.named(test)}\t{slow_tests.TARGET}\t-\tmoved from {OTHER}\n",
                )):
                    if not check(head, base, rules(head, **kept | {test: raised}), row):
                        yield f"{test} passes with {raised}, above {source} at the base"

        self.each(holds)

    @contextlib.contextmanager
    def sides(self):
        """An empty tree, which is the current directory, and the files of the change base."""
        with TemporaryDirectory() as root, contextlib.chdir(root), contextlib.redirect_stdout(io.StringIO()):
            for side in (Path(), Path("base")):
                for path, text in ((".bazelrc", RC), (WORKFLOW, BUILD), ("bazel/casecap/graph.py", "")):
                    (side / path).parent.mkdir(parents=True, exist_ok=True)
                    (side / path).write_text(text)
            yield Path(), Path("base")

    def test_no_exception_to_the_size_grows(self):
        budget = {"size": "medium", "timeout": "moderate"}

        def row(label, deadline, source=None):
            return "\t".join([label, *budget.values(), str(deadline), *([source] if source else [])]) + "\n"

        def check(head, test, deadline, listed, old, old_listed):
            (root / size_ratchet.EXCEPTIONS).write_text(listed)
            (files / size_ratchet.EXCEPTIONS).write_text(old_listed)
            with mock.patch.object(size_ratchet, "base_graph", return_value=old):
                return size_ratchet.check(rules(head, **{test: {**budget, "deadline": deadline}}), root).errors

        def holds(base, head):
            for test in head.tests:
                name, source = head.named(test), head.source(test, base)
                if source is None:
                    if not check(head, test, 180, row(name, 180), rules(base), ""):
                        yield f"{test} is new and passes with an exception of its own"
                    continue
                old_name = base.named(source)
                old = rules(base, **{source: {**budget, "deadline": 180}}), row(old_name, 180)
                moved = old_name if old_name != name else None
                for problem in check(head, test, 180, row(name, 180, moved), *old):
                    yield f"refused with the exception of the base: {problem}"
                for seconds, listed in ((181, row(name, 181, moved)), (180, "")):
                    if not check(head, test, seconds, listed, *old):
                        yield f"{test} passes with {seconds} s and the list {listed!r}, above {source} at the base"

        with self.sides() as (root, files), mock.patch.dict(os.environ, LEGION_BASE_SHA="a" * 40), \
                mock.patch.object(size_ratchet, "files_at", return_value=files):
            self.each(holds)

    def test_no_case_takes_more_time(self):
        seconds = dict(zip([NAME, *PARTS], (20, 25, 35, 45)))

        def check(base, head, limits):
            """The problems of head with limits, {the label of a row: its seconds and the label it moved from}."""
            sides = ((root, limits), (files, {base.owner(test): (seconds[base.owner(test)], None) for test in base.tests}))
            for side, listed in sides:
                (side / case_graph.EXCEPTIONS).write_text("".join(
                    f"{label}\tgo\t{case_graph.compact(CASE)}\t{cap}\t"
                    f"{case_graph.compact([source, 'go', CASE]) if source else '-'}\n"
                    for label, (cap, source) in sorted(listed.items())))
            fragments = {label: f"{case_graph.FRAGMENT_LABEL}{label.removeprefix('//').replace(':', '/')}.tsv" for label in limits}
            for label, fragment in fragments.items():
                path = Path(case_graph.path_of(fragment))
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(f"{case_graph.compact(CASE)}\t{limits[label][0]}\n")
            problems, earlier = [], rules(base)
            graph = rules(head, **{test: {"fragment": fragments.get(head.owner(test))} for test in head.tests})
            with mock.patch.object(stale, "check_go"):
                case_graph.check(graph, root, dict.fromkeys(graph.tests(), 60), "base", files, problems, [],
                                 changes={str(case_graph.EXCEPTIONS): None}, earlier=earlier,
                                 base_tests={OTHER, *map(base.named, base.tests)})
            return problems

        def holds(base, head):
            held = {}
            for test in head.tests:
                if (source := head.source(test, base)) is not None:
                    held.setdefault(head.owner(test), []).append(base.owner(source))
            owners = {base.owner(test) for test in base.tests}
            limits = {label: (min(seconds[source] for source in sources),
                              None if label in owners else min(sources, key=seconds.get))
                      for label, sources in held.items()}
            kept = check(base, head, limits)
            if all(sources == [label] * len(sources) for label, sources in held.items()):
                for problem in kept:
                    yield f"refused with the limits of the base: {problem}"
            for label, (cap, source) in limits.items():
                for what, changed in (("no limit", {}), (f"{cap + 1} s", {label: (cap + 1, source)})):
                    rest = {other: row for other, row in limits.items() if other != label}
                    if not set(check(base, head, rest | changed)) - set(kept):
                        yield f"the case of {label} passes with {what}, above {cap} s at the base"

        with self.sides() as (root, files):
            self.each(holds)


if __name__ == "__main__":
    unittest.main()
