"""Run the selection over every small change of a split test's names. No Git or Bazel process runs.

A change is a pair of trees of one package. Each has any of the tests <name>, <name>_shard_1, <name>_shard_2 and
<name>_shard_3, and can have a suite of any of the parts as <name>. The comparison base requires each of its tests.
"""

import contextlib
import importlib.util
import io
import itertools
import unittest
from pathlib import Path
from typing import NamedTuple
from unittest import mock

SPEC = importlib.util.spec_from_file_location('ci_required', Path(__file__).absolute().with_name('ci-required.py'))
SELECTOR = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(SELECTOR)
NAME = '//pkg:x_test'
PARTS = [f'{NAME}_shard_{number}' for number in (1, 2, 3)]
FIRST = PARTS[0]


class Tree(NamedTuple):
    tests: tuple
    suite: tuple = ()
    demoted: tuple = ()

    @property
    def split(self):
        return len(self.suite) > 1 and self.suite == tuple(PARTS[:len(self.suite)]) == self.tests

    @property
    def small(self):
        return set(self.tests).difference(self.demoted[:1])

    def others(self):
        return set(self.tests) - {NAME, FIRST}

    def rows(self, query):
        rules = [(label, 'sh_test', ['manual'] if self.demoted == (label, 'manual') else []) for label in self.tests
                 if 'attr(size' not in query or self.demoted != (label, 'large')]
        if self.suite and 'attr(size' not in query:
            rules.append((NAME, 'test_suite', ['manual']))
        found = [{'type': 'RULE', 'rule': {'name': label, 'ruleClass': kind, 'attribute': [
            {'name': 'tags', 'stringListValue': tags},
            {'name': 'tests', 'stringListValue': list(self.suite) if kind == 'test_suite' else []},
        ]}} for label, kind, tags in rules]
        if 'filter(' in query:
            found.append({'type': 'SOURCE_FILE', 'sourceFile': {'name': '//pkg:BUILD.bazel'}})
        return [(str(row), row) for row in found]

    def __str__(self):
        names = ' '.join(label.removeprefix('//pkg:') + (f' ({self.demoted[1]})' if label in self.demoted else '')
                         for label in self.tests) or 'no test'
        return names + (f' and a suite of {" ".join(part[-1] for part in self.suite)}' if self.suite else '')


def subsets(labels, least=0):
    return itertools.chain.from_iterable(itertools.combinations(labels, size) for size in range(least, len(labels) + 1))


BASES = [*(Tree(tests) for tests in subsets([NAME, *PARTS])),
         *(Tree(tests, suite) for tests in subsets(PARTS, 1) for suite in subsets(tests, 1))]
HEADS = [tree._replace(demoted=demoted) for tree in BASES
         for demoted in ((), *itertools.product(tree.tests, ('large', 'manual')))]


def keeps(test, base, head, named):
    """Whether the change may end test, required at base. named: the selector names <name>, and so each part that stands
    for it."""
    if test in head.small:
        return True
    if test == NAME and head.split:
        return set(head.tests) == head.small and (
            not named or base.split or set(base.tests) - {NAME} == head.others())
    if named and test == FIRST and base.split:
        return test not in head.tests and NAME in head.small and base.others() == head.others()
    return not (named and (test == NAME or base.split)) and test not in head.tests and not (test == NAME and head.suite)


class EveryChangeOfASplitTestsNames(unittest.TestCase):
    def select(self, base, head, named, macro):
        """The selected tests of pkg, or the refusal."""
        trees, changed = {'base': base, None: head}, set() if macro else {'pkg'}
        inputs = (changed, changed, set(), set(), {}, {'pkg': '100644'}, {'pkg': '100644'}, [], False, False, (), set(), set())
        out = io.StringIO()
        with mock.patch.object(SELECTOR, 'query_rows', lambda query, cwd=None, **_: trees[cwd].rows(query)), \
                mock.patch.object(SELECTOR, 'changed_inputs', return_value=inputs), \
                contextlib.redirect_stdout(out), contextlib.redirect_stderr(io.StringIO()) as error:
            try:
                SELECTOR.select('base', 'head')
            except SystemExit as refusal:
                return f'{error.getvalue()}{refusal}'
        return {label for label in out.getvalue().splitlines() if label.startswith('//pkg:')}

    def each(self, named, macro=False):
        answers = {name: value for name, value in {
            'vet_status_pipe': None, 'census_inputs': None, 'census_wanted': False, 'routes_removed': False,
            'related_targets': {NAME} if named and not macro else set(), 'path_targets': set(),
            'reads_dispatch_graph': False, 'macros_changed': macro, 'go_imports_changed': False,
            'workspace_changed': False, 'comparison_workspace': 'base', 'gazelle_changed': False,
            'vet_native_modules': None, 'build_service': False, 'quarantined': set(), 'check_kept': None,
        }.items()}
        tables = {'RELATED_TESTS': {'pkg': {'x_test'}}, 'NAMED_LABELS': {NAME}} if named else {}
        wrong = []
        with mock.patch.multiple(SELECTOR, **{name: mock.Mock(return_value=value) for name, value in answers.items()},
                                 **tables):
            for base, head in itertools.product(BASES, HEADS):
                required = [NAME, *base.tests] if named and base.split else base.tests
                if macro:
                    required = [test for test in required if test == NAME or base.split]
                wanted = all(keeps(test, base, head, named) for test in required)
                if named and (head.split or not macro):
                    wanted = wanted and (head.split and set(head.tests) == head.small or NAME in head.small)
                found = self.select(base, head, named, macro)
                if wanted != isinstance(found, set):
                    wrong.append(f'from {base} to {head}: {"refused: " + found if wanted else "passes"}')
                elif wanted and found != (set() if macro else head.small):
                    wrong.append(f'from {base} to {head}: selects {sorted(found)}')
        self.assertEqual([], wrong[:20], f'{len(wrong)} in all')

    def test_a_test_that_the_selector_does_not_name(self):
        self.each(named=False)

    def test_a_test_that_the_selector_names(self):
        self.each(named=True)

    def test_a_test_that_the_selector_names_when_a_bzl_file_changes(self):
        self.each(named=True, macro=True)


if __name__ == '__main__':
    unittest.main()
