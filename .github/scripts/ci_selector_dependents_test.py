"""Which packages a larger selection takes because they depend on the change (dependent_packages), and which of their
tests it runs. The fake Bazel answers from a graph that each case writes beside it, and records each call."""
import json
import subprocess
import sys
import unittest

from ci_selector_guards_test import RequiredFixture


GRAPH_BAZEL = '#!' + sys.executable + r'''
import json
import os
import re
import sys
from pathlib import Path

here = Path(__file__).parent
graph = json.loads((here / 'graph.json').read_text())
args, query = sys.argv[1:], sys.argv[-1]
with (here / 'calls').open('a') as calls:
    calls.write(json.dumps({'cwd': os.getcwd(), 'args': args}) + '\n')
inputs = '--noproto:rule_inputs_and_outputs' not in args
attrs = next((arg.partition('=')[2] for arg in args if arg.startswith('--proto:output_rule_attrs=')), '').split(',')
builds = {}
for directory, names, files in os.walk(here):
    names[:] = [name for name in names if name != '.git' and not Path(directory, name, '.git').exists()]
    for name in ('BUILD', 'BUILD.bazel'):
        if name in files:
            package = Path(directory).relative_to(here).as_posix()
            builds[package if package != '.' else ''] = name


def package_of(label):
    return label[2:].partition(':')[0]


def rule_row(label, kind, size, tags, reads):
    rule, attributes = {'name': label, 'ruleClass': kind}, []
    if 'tags' in attrs:
        attributes.append({'name': 'tags', 'stringListValue': tags})
    if 'size' in attrs and size:
        attributes.append({'name': 'size', 'stringValue': size})
    if attributes:
        rule['attribute'] = attributes
    if inputs and reads:
        rule['ruleInput'] = reads
    return {'type': 'RULE', 'rule': rule}


def emit(row):
    print(row if isinstance(row, str) else json.dumps(row))


def build_row(package):
    return {'type': 'SOURCE_FILE', 'sourceFile': {'name': f'//{package}:{builds[package]}'}}


rules = graph['rules']
if query.startswith('//... '):
    if graph.get('status'):
        sys.exit(f'ERROR: {graph.get("error", "the query failed")}')
    loaded = set(builds) - set(graph.get('unloaded', []))
    for package in sorted(loaded):
        emit(build_row(package))
    for label, (kind, size, tags, reads) in sorted(rules.items()):
        if package_of(label) in loaded:
            emit(rule_row(label, kind, size, tags, reads))
    for label, rule in sorted(graph.get('generated', {}).items()):
        emit({'type': 'GENERATED_FILE', 'generatedFile': {'name': label, 'generatingRule': rule}})
    for row in graph.get('rows', []):
        emit(row)
    sys.exit(0)
if query.startswith('set('):
    wanted = query[4:-1].split()
    missing = {package_of(pattern) for pattern in wanted} - set(builds)
    if missing:
        sys.exit(f'ERROR: no such package: {sorted(missing)}')
    packages = {package_of(pattern) for pattern in wanted if pattern.endswith(':*') or
                (pattern.endswith(':all') and pattern not in rules)}
    for label, (kind, size, tags, reads) in sorted(rules.items()):
        if label in wanted or package_of(label) in packages:
            emit(rule_row(label, kind, size, tags, reads))
    sys.exit(0)
pool = re.search(r'set\(([^)]*)\)', query)[1].split()
packages = {word[2:].removesuffix(':*') for word in pool if word.endswith(':*')}
if packages - set(builds):
    sys.exit(f'ERROR: no such package: {sorted(packages - set(builds))}')
sizes = re.search(r'attr\(size, "([^"]*)"', query)
for package in sorted(packages - set(graph.get('second_unloaded', []))):
    emit(build_row(package))
for label, (kind, size, tags, reads) in sorted(rules.items()):
    if package_of(label) not in packages and label not in pool:
        continue
    if 'kind(".*_test rule$"' in query and not kind.endswith('_test'):
        continue
    if sizes and not (size and re.search(sizes[1], size)):
        continue
    emit(rule_row(label, kind, size, tags, reads))
'''

D = 'packages/daemon/internal'
PROCGROUP, LAUNCHER, LEAKGUARD, OTHER, SECOND = (f'{D}/{name}' for name in (
    'procgroup', 'launcher', 'leakguard', 'other', 'second'))
PARENT, KEPT_READER, MOVING_READER = f'{D}/parent', f'{D}/kept_reader', f'{D}/moving_reader'
GONE_READER = f'{D}/gone_reader'
EMPTY = f'{D}/empty'
EXCLUDED = ('web/node_modules/dep', 'ignored')
SHARDS = [f'//{LAUNCHER}:launcher_test_shard_{part}' for part in (1, 2)] + [f'//{LEAKGUARD}:leakguard_test_shard_1']
OWN = [f'//{PROCGROUP}:procgroup_alone_test', f'//{PROCGROUP}:procgroup_medium_test']
ALONE = f'//{LEAKGUARD}:leakguard_alone_test'
LARGER = sorted(SHARDS + OWN)
DEPENDS = [f'Depends on the change: //{LAUNCHER}', f'Depends on the change: //{LEAKGUARD}']
BUILD_FILTER = r'union filter(":BUILD(\.bazel)?$", $pool)'
QUERY_FLAGS = ['query', '--package_path=%workspace%', '--nokeep_going', '--order_output=no',
               '--output=streamed_jsonproto', '--proto:output_rule_attrs=tags', '--noproto:rule_inputs_and_outputs']
REQUIRED_QUERY = (f'let pool = set(//{PROCGROUP}:* //:gazelle_test) in attr(size, "^small$", '
                  f'kind(".*_test rule$", $pool)) {BUILD_FILTER}')
MEDIUM_QUERY = (f'let pool = set(//{PROCGROUP}:*) in attr(size, "^medium$", kind(".*_test rule$", $pool)) '
                f'{BUILD_FILTER}')
WITHOUT_THE_WALK = {
    'required': (0, f'//:gazelle_test\n//{PROCGROUP}:procgroup_test\n//packages/daemon:go_vet_darwin\n'
                    '//packages/daemon:go_vet_e2e\n',
                 f'Changed package: //{PROCGROUP}\nChanged module: //packages/daemon\nRequired: 4 targets\n',
                 [(checkout, [*QUERY_FLAGS, REQUIRED_QUERY]) for checkout in ('tested', 'base')]),
    'medium': (0, f'//{PROCGROUP}:procgroup_alone_test\n//{PROCGROUP}:procgroup_medium_test\n',
               f'Changed package: //{PROCGROUP}\nMedium: 2 targets\n',
               [('tested', [*QUERY_FLAGS, '--lockfile_mode=error', MEDIUM_QUERY])]),
}


def label(package, name):
    return f'//{package}:{name}'


def graph(files, nested=False):
    """The graph of a tree that holds these files of the fixture. A rule is [kind, size, tags, inputs]."""
    library = [label(PROCGROUP, name) for name in ('procgroup.go', 'old.go', 'added.go')
               if f'{PROCGROUP}/{name}' in files]
    reads = [label(PROCGROUP, 'procgroup')]
    rules = {
        '//:gazelle_test': ['sh_test', 'small', [], ['//:BUILD.bazel']],
        '//:tree': ['filegroup', None, [], ['//:BUILD.bazel']],
        label(PROCGROUP, 'procgroup'): ['go_library', None, [], library],
        label(PROCGROUP, 'sibling'): ['go_library', None, [], [label(PROCGROUP, 'sibling.go')]],
        label(PROCGROUP, 'procgroup_test'): ['go_test', 'small', [], reads],
        label(PROCGROUP, 'procgroup_medium_test'): ['go_test', 'medium', [], reads],
        label(PROCGROUP, 'procgroup_alone_test'): ['go_test', 'medium', ['exclusive-if-local'], reads],
        label(LAUNCHER, 'launcher'): ['go_library', None, [], [
            label(LAUNCHER, 'launcher.go'), label(PROCGROUP, 'procgroup'), label(PROCGROUP, 'stamp.bzl')]],
        label(LAUNCHER, 'launcher_gen'): ['genrule', None, [], [label(LAUNCHER, 'launcher.go')]],
        label(LAUNCHER, 'launcher_unit_test'): ['go_test', 'small', [], [label(LAUNCHER, 'launcher')]],
        **{shard: ['go_test', 'medium', ['requires-userns'], [label(LAUNCHER, 'launcher')]] for shard in SHARDS[:2]},
        label(LAUNCHER, 'launcher_manual_test'): ['go_test', 'medium', ['manual'], [label(LAUNCHER, 'launcher')]],
        label(LEAKGUARD, 'leakguard'): ['go_library', None, [], [
            label(LEAKGUARD, 'leakguard.go'), label(PROCGROUP, 'procgroup')]],
        SHARDS[2]: ['go_test', 'medium', [], [label(LEAKGUARD, 'leakguard')]],
        ALONE: ['go_test', 'medium', ['exclusive-if-local'], [label(LEAKGUARD, 'leakguard')]],
        label(OTHER, 'other'): ['go_library', None, [], [label(OTHER, 'other.go'), label(PROCGROUP, 'sibling')]],
        label(OTHER, 'other_test'): ['go_test', 'medium', [], [label(OTHER, 'other')]],
        label(SECOND, 'second'): ['go_library', None, [], [label(SECOND, 'second.go'), label(LAUNCHER, 'launcher')]],
        label(SECOND, 'second_test'): ['go_test', 'medium', [], [label(SECOND, 'second')]],
        label(PARENT, 'kept'): ['filegroup', None, [], [label(PARENT, 'kept.go')]],
        label(PARENT, 'moving'): ['filegroup', None, [], [] if nested else [
            label(PARENT, f'nested/{name}') for name in ('asset.txt', 'gone.txt') if f'{PARENT}/nested/{name}' in files]],
        label(PARENT, 'going'): ['filegroup', None, [], [label(PARENT, 'nested/gone.txt')] if not nested and
                                 f'{PARENT}/nested/gone.txt' in files else []],
        label(KEPT_READER, 'reader'): ['filegroup', None, [], [label(PARENT, 'kept')]],
        label(KEPT_READER, 'kept_reader_test'): ['go_test', 'medium', [], [label(KEPT_READER, 'reader')]],
        label(MOVING_READER, 'reader'): ['filegroup', None, [], [label(PARENT, 'moving')]],
        label(MOVING_READER, 'moving_reader_test'): ['go_test', 'medium', [], [label(MOVING_READER, 'reader')]],
        label(GONE_READER, 'reader'): ['filegroup', None, [], [label(PARENT, 'going')]],
        label(GONE_READER, 'gone_reader_test'): ['go_test', 'medium', [], [label(GONE_READER, 'reader')]],
    }
    if nested:
        rules[label(f'{PARENT}/nested', 'asset')] = ['filegroup', None, [], [label(f'{PARENT}/nested', 'asset.txt')]]
    return {'rules': rules, 'generated': {label(LAUNCHER, 'gen.txt'): label(LAUNCHER, 'launcher_gen')},
            'unloaded': list(EXCLUDED)}


class DependentsTest(RequiredFixture):
    def setUp(self):
        super().setUp()
        self.write('.gitignore', '/base/\n/calls\n/graph.json\n/query\n/results\n')
        self.write('bazel', GRAPH_BAZEL)
        (self.root / 'bazel').chmod(0o755)
        self.write('REPO.bazel', 'ignore_directories([".git", "**/node_modules"])\n')
        self.write('.bazelignore', '# Bazel leaves these out.\nignored\n')
        for package in (PROCGROUP, LAUNCHER, LEAKGUARD, OTHER, SECOND, PARENT, KEPT_READER, MOVING_READER, GONE_READER,
                        EMPTY, *EXCLUDED):
            self.write(f'{package}/BUILD.bazel', '# rules\n')
        for path in (f'{PROCGROUP}/procgroup.go', f'{PROCGROUP}/sibling.go', f'{PROCGROUP}/old.go',
                     f'{LAUNCHER}/launcher.go', f'{LEAKGUARD}/leakguard.go', f'{OTHER}/other.go',
                     f'{SECOND}/second.go', f'{PARENT}/kept.go'):
            self.write(path, f'package {path.rpartition("/")[0].rpartition("/")[2]}\n')
        self.write(f'{PROCGROUP}/defs.bzl', 'def macro():\n    pass\n')
        self.write(f'{PROCGROUP}/stamp.bzl', 'STAMP = 1\n')
        self.write(f'{PARENT}/nested/asset.txt', 'asset\n')
        self.base = self.commit()

    def files(self, commit):
        return set(self.git('ls-tree', '-r', '--name-only', commit).splitlines())

    def head(self, change, base=None):
        """The commit that change makes on base: a dict of paths to new text, or None to delete the path."""
        self.git('checkout', '-q', '--detach', base or self.base)
        for path, text in change.items():
            if text is None:
                (self.root / path).unlink()
            else:
                self.write(path, text)
        return self.commit()

    def checkout(self, head, graph_of_head=None, base_graph=None):
        """Check out head beside a comparison checkout of self.base, each with its graph, and clear the call logs."""
        workspace = self.root / 'base'
        if not workspace.exists():
            self.comparison('')
        self.git('-C', str(workspace), 'checkout', '-q', '--detach', self.base)
        self.git('checkout', '-q', '--detach', head)
        for tree, commit, written in ((self.root, head, graph_of_head), (workspace, self.base, base_graph)):
            (tree / 'graph.json').write_text(json.dumps(written or graph(self.files(commit))))
            (tree / 'calls').unlink(missing_ok=True)
        return workspace

    def larger(self, head, *, fails=False, **graphs):
        self.checkout(head, **graphs)
        return self.select(head, mode=('larger',), fails=fails)

    def invocations(self):
        checkouts = {str(self.root): 'tested', str(self.root / 'base'): 'base'}
        return [(checkouts.get(call['cwd'], call['cwd']), call['args'])
                for tree in (self.root, self.root / 'base') if (tree / 'calls').exists()
                for call in map(json.loads, (tree / 'calls').read_text().splitlines())]

    def calls(self):
        return [args[-1] for _, args in self.invocations()]

    def planted(self):
        return self.head({f'{PROCGROUP}/procgroup.go': 'package procgroup\n\n// planted\n'})

    def selected(self, result):
        return sorted(result.stdout.split()), sorted(line for line in result.stderr.splitlines()
                                                     if line.startswith(('Depends on the change:', 'Runs alone')))

    def test_a_procgroup_change_selects_the_larger_tests_of_launcher_and_leakguard(self):
        result = self.larger(self.planted())
        self.assertEqual((LARGER, sorted(DEPENDS + [f'Runs alone, so left out: {ALONE}'])), self.selected(result),
                         result.stderr)
        self.assertNotIn(label(OTHER, 'other_test'), result.stdout)
        self.assertEqual(1, sum(call.startswith('//... ') for call in self.calls()), self.calls())

    def test_b_required_and_medium_selections_are_those_without_the_walk(self):
        head = self.planted()
        workspace = self.checkout(head)
        for mode, expected in WITHOUT_THE_WALK.items():
            with self.subTest(mode=mode):
                for tree in (self.root, workspace):
                    (tree / 'calls').unlink(missing_ok=True)
                result = subprocess.run([sys.executable, '-I', str(workspace / '.github/scripts/ci-required.py'),
                                         self.base, head, mode], env=self.env, cwd=self.root, capture_output=True,
                                        text=True)
                self.assertEqual(expected, (result.returncode, result.stdout, result.stderr, self.invocations()))

    def test_c_a_build_edit_seeds_its_package(self):
        result = self.larger(self.head({f'{PROCGROUP}/BUILD.bazel': '# rules, edited\n'}))
        labels, _ = self.selected(result)
        self.assertLessEqual({*SHARDS, label(OTHER, 'other_test')}, set(labels), result.stderr)
        self.assertNotIn(label(SECOND, 'second_test'), labels)

    def test_c_a_split_seeds_the_parent_rules_that_lost_a_moved_file(self):
        head = self.head({f'{PARENT}/nested/BUILD.bazel': '# rules\n'})
        base_graph = graph(self.files(self.base))
        base_graph['rules'][label(PARENT, 'all')] = ['filegroup', None, [], []]
        result = self.larger(head, graph_of_head=graph(self.files(head), nested=True), base_graph=base_graph)
        labels, lines = self.selected(result)
        self.assertIn(label(MOVING_READER, 'moving_reader_test'), labels, result.stderr)
        self.assertNotIn(label(KEPT_READER, 'kept_reader_test'), labels, result.stderr)
        self.assertEqual([f'Depends on the change: //{MOVING_READER}'], lines)
        self.assertIn(f'set(//{PARENT}:*)', self.calls())

    def test_c_a_merge_seeds_the_moved_files_by_their_labels_in_the_parent(self):
        self.base = self.head({f'{PARENT}/nested/BUILD.bazel': '# rules\n'})
        head = self.head({f'{PARENT}/nested/BUILD.bazel': None})
        result = self.larger(head, base_graph=graph(self.files(self.base), nested=True))
        labels, lines = self.selected(result)
        self.assertIn(label(MOVING_READER, 'moving_reader_test'), labels, result.stderr)
        self.assertNotIn(label(KEPT_READER, 'kept_reader_test'), labels, result.stderr)
        self.assertEqual([f'Depends on the change: //{MOVING_READER}'], lines)

    def test_c_a_split_that_deletes_a_file_seeds_the_parent_rules_through_the_files_that_stay(self):
        self.base = self.head({f'{PARENT}/nested/gone.txt': 'gone\n'})
        head = self.head({f'{PARENT}/nested/BUILD.bazel': '# rules\n', f'{PARENT}/nested/gone.txt': None})
        base_graph = graph(self.files(self.base))
        going, moving = (base_graph['rules'][label(PARENT, name)][3] for name in ('going', 'moving'))
        self.assertEqual(([label(PARENT, 'nested/gone.txt')], [label(PARENT, f'nested/{name}') for name in (
            'asset.txt', 'gone.txt')]), (going, moving))
        result = self.larger(head, graph_of_head=graph(self.files(head), nested=True), base_graph=base_graph)
        labels, lines = self.selected(result)
        self.assertIn(label(MOVING_READER, 'moving_reader_test'), labels, result.stderr)
        self.assertNotIn(label(GONE_READER, 'gone_reader_test'), labels, result.stderr)
        self.assertEqual([f'Depends on the change: //{MOVING_READER}'], lines)
        self.assertIn(f'set(//{PARENT}:*)', self.calls())

    def test_d_a_deleted_file_seeds_its_package(self):
        head = self.head({f'{PROCGROUP}/old.go': None})
        self.assertNotIn(label(PROCGROUP, 'old.go'), json.dumps(graph(self.files(head))))
        result = self.larger(head)
        labels, _ = self.selected(result)
        self.assertLessEqual({*SHARDS, label(OTHER, 'other_test')}, set(labels), result.stderr)

    def test_d_a_cross_package_reader_is_selected_when_its_file_is_deleted(self):
        self.base = self.head({f'{PROCGROUP}/example.txt': 'example\n'})
        head = self.head({f'{PROCGROUP}/example.txt': None})
        head_graph = graph(self.files(head))
        head_graph['rules'][label(SECOND, 'second')][3] = [label(PROCGROUP, 'example.txt')]
        result = self.larger(head, graph_of_head=head_graph)
        labels, _ = self.selected(result)
        self.assertIn(label(SECOND, 'second_test'), labels, result.stderr)

    def test_d_a_rule_that_reads_a_changed_build_file_is_selected(self):
        head = self.head({f'{PROCGROUP}/BUILD.bazel': '# rules, edited\n'})
        head_graph = graph(self.files(head))
        head_graph['rules'][label(SECOND, 'second')][3] = [label(PROCGROUP, 'BUILD.bazel')]
        result = self.larger(head, graph_of_head=head_graph)
        labels, _ = self.selected(result)
        self.assertIn(label(SECOND, 'second_test'), labels, result.stderr)

    def test_d_a_reader_of_a_removed_package_is_selected(self):
        package = f'{D}/removed'
        self.base = self.head({f'{package}/BUILD.bazel': 'filegroup(name = "lib", srcs = ["asset.txt"])\n',
                               f'{package}/asset.txt': 'example\n'})
        head = self.head({f'{package}/BUILD.bazel': None, f'{package}/asset.txt': None})
        head_graph = graph(self.files(head))
        head_graph['rules'][label(SECOND, 'second')][3] = [label(package, 'lib')]
        head_graph['rules'][label(OTHER, 'other')][3] = [f'@external{label(package, "lib")}']
        result = self.larger(head, graph_of_head=head_graph)
        labels, _ = self.selected(result)
        self.assertIn(label(SECOND, 'second_test'), labels, result.stderr)
        self.assertNotIn(label(OTHER, 'other_test'), labels, result.stderr)

    def test_e_a_load_only_bzl_edit_adds_no_package(self):
        self.base = self.head({f'{LAUNCHER}/BUILD.bazel': f'load("//{PROCGROUP}:defs.bzl", "macro")\nmacro()\n'})
        result = self.larger(self.head({f'{PROCGROUP}/defs.bzl': 'def macro():\n    return 1\n'}))
        self.assertEqual((sorted(OWN), []), self.selected(result), result.stderr)

    def test_e_a_bzl_file_that_a_rule_reads_seeds_its_label(self):
        result = self.larger(self.head({f'{PROCGROUP}/stamp.bzl': 'STAMP = 2\n'}))
        labels, lines = self.selected(result)
        self.assertEqual([f'Depends on the change: //{LAUNCHER}', f'Depends on the change: //{SECOND}'], lines,
                         result.stderr)
        self.assertEqual(sorted(OWN + SHARDS[:2] + [label(SECOND, 'second_test')]), labels)

    def test_f_a_dependent_packages_exclusive_test_is_left_out_and_named(self):
        result = self.larger(self.planted())
        alone = [label for label in result.stdout.split() if 'alone' in label]
        named = [line for line in result.stderr.splitlines() if line.startswith('Runs alone')]
        self.assertEqual(([OWN[0]], [f'Runs alone, so left out: {ALONE}']), (alone, named), result.stderr)

    def test_g_a_dependent_packages_manual_test_is_left_out(self):
        result = self.larger(self.planted())
        self.assertEqual(SHARDS[:2], [label for label in result.stdout.split() if label.startswith(f'//{LAUNCHER}:')],
                         result.stderr)

    def test_h_the_walk_takes_one_step(self):
        result = self.larger(self.planted())
        labels, lines = self.selected(result)
        self.assertIn(SHARDS[0], labels, result.stderr)
        self.assertNotIn(label(SECOND, 'second_test'), labels, result.stderr)
        self.assertNotIn(f'Depends on the change: //{SECOND}', lines)

    def test_i_a_graph_that_could_lose_a_package_fails_the_selection(self):
        head = self.planted()
        rule = {'type': 'RULE', 'rule': {'name': label(LAUNCHER, 'extra'), 'ruleClass': 'filegroup'}}
        cases = {
            'an invalid rule name': ({'rows': [{**rule, 'rule': {**rule['rule'], 'name': f'{LAUNCHER}:extra'}}]},
                                     'is not a //package:target label'),
            'an empty target': ({'rows': [{**rule, 'rule': {**rule['rule'], 'name': f'//{LAUNCHER}:'}}]},
                                'is not a //package:target label'),
            'inputs that are not a list': ({'rows': [{**rule, 'rule': {**rule['rule'], 'ruleInput': '//a:b'}}]},
                                           'rule inputs that are not a list of labels'),
            'inputs that are not labels': ({'rows': [{**rule, 'rule': {**rule['rule'], 'ruleInput': [1]}}]},
                                           'rule inputs that are not a list of labels'),
            'no rule': ({'rules': {}}, 'Bazel gave no rule for //... union'),
            'no rule inputs': ({'rules': {name: [*row[:3], []] for name, row in graph(self.files(head))['rules'].items()}},
                               'Bazel gave no rule inputs for //... union'),
            'a nonzero exit': ({'status': 1, 'error': 'planted failure'}, 'returned non-zero exit status 1'),
            'a package missing': ({'unloaded': [*EXCLUDED, LEAKGUARD]}, 'Bazel did not enumerate packages of the '
                                  f"tested tree for //... union filter(\":BUILD(\\.bazel)?$\", //...:*): ['{LEAKGUARD}']"),
            'valid source and root rows': ({'rows': [
                {'type': 'SOURCE_FILE', 'sourceFile': {'name': label(LAUNCHER, 'launcher.go')}},
                {'type': 'RULE', 'rule': {'name': '//:extra', 'ruleClass': 'filegroup', 'ruleInput': ['//:tree']}}]},
                None),
        }
        for case, (change, message) in cases.items():
            with self.subTest(case=case):
                result = self.larger(head, graph_of_head={**graph(self.files(head)), **change}, fails=bool(message))
                if message:
                    self.assertIn(message, result.stderr)
                    self.assertTrue(case != 'a nonzero exit' or 'ERROR: planted failure' in result.stderr, result.stderr)
                else:
                    self.assertEqual(LARGER, sorted(result.stdout.split()), result.stderr)
        result = self.larger(head)
        self.assertNotIn(EMPTY, json.dumps(graph(self.files(head))['rules']))
        self.assertEqual(LARGER, sorted(result.stdout.split()), result.stderr)

    def test_j_an_added_file_seeds_its_label(self):
        head = self.head({f'{PROCGROUP}/added.go': 'package procgroup\n'})
        result = self.larger(head)
        labels, _ = self.selected(result)
        self.assertLessEqual(set(SHARDS), set(labels), result.stderr)
        self.assertNotIn(label(OTHER, 'other_test'), labels)

    def test_k_a_dependent_package_that_the_second_query_lost_fails_the_selection(self):
        head = self.planted()
        result = self.larger(head, graph_of_head={**graph(self.files(head)), 'second_unloaded': [LAUNCHER]}, fails=True)
        self.assertIn(f"Bazel did not enumerate packages: ['{LAUNCHER}']", result.stderr)


if __name__ == '__main__':
    unittest.main()
