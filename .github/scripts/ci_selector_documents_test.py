"""Which tests a change of Dispatch's API documents selects, and what a route that leaves them adds."""
import contextlib
import json
import os
import runpy
import subprocess
import sys
import unittest
import unittest.mock

from ci_selector_guards_test import RequiredFixture, SCRIPT


RULE_BAZEL = '#!' + sys.executable + r'''
import json
import re
import sys
from pathlib import Path

rules = json.loads(Path(__file__).with_name('rules.json').read_text())
tokens = re.findall(r'"[^"]*"|[^\s(),"]+|[(),]', sys.argv[-1])
sets = {}


def expression():
    found = term()
    while tokens and tokens[0] in ('union', 'except'):
        found = found | term() if tokens.pop(0) == 'union' else found - term()
    return found


def term():
    word = tokens.pop(0)
    if word in sets:
        return sets[word]
    following = tokens.pop(0)
    if word == 'let':
        tokens.pop(0)
        sets['$' + following] = expression()
        tokens.pop(0)
        return expression()
    if word == 'set':
        patterns = tokens[:tokens.index(')')]
        del tokens[:len(patterns) + 1]
        return {label for label in rules if label.partition(':')[0] + ':*' in patterns}
    words = []
    while tokens[1] == ',':
        words.append(tokens.pop(0).strip('"'))
        tokens.pop(0)
    found = expression()
    tokens.pop(0)
    if word == 'attr':
        return {label for label in found if re.search(words[1], shown(rules[label].get(words[0], [])))}
    if word == 'kind':
        return {label for label in found if re.search(words[0], rules[label]['kind'] + ' rule')}
    if word == 'same_pkg_direct_rdeps':
        return {label for label, rule in rules.items() for held in found
                if label.partition(':')[0] == held.partition(':')[0]
                and any(held in value for value in rule.values() if isinstance(value, list))}
    sys.exit(f'This Bazel does not know {word}')


def shown(value):
    return f'[{", ".join(value)}]' if isinstance(value, list) else value


for label in expression():
    print(json.dumps({'type': 'RULE', 'rule': {'name': label}}))
'''


class ApiDocumentTest(RequiredFixture):
    contracts = 'packages/contracts'
    api = 'packages/envoy/internal/dispatch/api/issues'
    route = api + '/route_api_v2_issues+get.go'
    v1_route = api + '/route_api_v1_issues+get.go'
    row = 'Method: http.MethodGet, Pattern: "/issues", Versions: routing.V1AndV2,\nDescription: "old",\n'
    census = 'packages/envoy/internal/dispatch/api/tests/issues'
    census_test = f'//{census}:issue_key_census_test'
    go_change = ['//:gazelle_test', census_test, '//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux']
    documents, generated = '//packages/contracts:api_documents', '//packages/contracts:api_generated'
    readers = [
        '//packages/envoy/cmd/dispatch:openapi_check',
        '//packages/envoy/cmd/dispatch:openapi_hooks_check',
        '//packages/envoy/cmd/merge-bot-check:merge-bot-check_test',
        '//packages/pi-legion:bun_test_controller_p0_api_fields',
        '//scripts/search-measure:unittest_measure_test',
    ]
    schemas = '//packages/pi-legion:bun_test_schemas_at_import'
    checkout = '//packages/envoy/cmd/dispatch:dispatch_checkout_builds_test'
    holders = ['//packages/envoy-client:data_test', '//packages/envoy-client:generated_test',
               '//packages/envoy-client:one_rule_away_test', '//packages/envoy-client:srcs_test']

    def setUp(self):
        super().setUp()
        self.write('.git/info/exclude', '/base\n/present\n/query\n/results\n/rules.json\n')
        self.tests = [*self.readers, self.checkout, self.schemas, '//packages/pi-legion:other_test']
        self.packages = sorted({label[2:].partition(':')[0] for label in self.tests})
        for package in (self.contracts, self.api, self.census, *self.packages):
            self.write(package + '/BUILD.bazel')
        self.write('packages/envoy-client/BUILD.bazel', f'sh_test(data = ["{self.documents}", "{self.generated}"])')
        self.write(self.route, self.row)
        self.write(self.v1_route, 'Method: http.MethodGet, Pattern: "/issues", Versions: routing.OnlyV1,\n')
        self.write('rule-bazel', RULE_BAZEL)
        (self.root / 'rule-bazel').chmod(0o755)
        client = '//packages/envoy-client:'
        documents, generated = self.documents, self.generated
        self.write('rules.json', json.dumps({client + name: {'kind': 'sh_test', 'size': 'small', **rule} for name, rule in {
            'data_test': {'data': ['//:other', documents], 'tags': ['cpu:2']},
            'generated_test': {'generated': [generated]},
            'srcs_test': {'srcs': [documents, '//:other']},
            'library': {'kind': 'sh_library', 'srcs': [generated]},
            'one_rule_away_test': {'deps': [client + 'library']},
            'binary': {'kind': 'sh_binary', 'deps': [client + 'library']},
            'two_rules_away_test': {'data': [client + 'binary']},
            'medium_test': {'size': 'medium', 'data': [generated]},
            'manual_test': {'data': [generated], 'tags': ['cpu:2', 'manual']},
            'other_target_test': {'data': [generated + '_page']},
        }.items()}))
        self.base = self.commit()
        self.workspace = self.comparison('')

    def rows(self, packages, without=''):
        return ''.join(f'source file //{package}:BUILD.bazel\n' for package in packages) + ''.join(
            f'sh_test rule {label}\n' for label in (*self.tests, self.census_test)
            if label != without and label[2:].partition(':')[0] in packages)

    def change(self, path, text):
        self.git('checkout', '-q', '--detach', self.base)
        if text is None:
            (self.root / path).unlink()
        else:
            self.write(path, text)
        return self.commit()

    def selected(self, path, text, packages):
        rows = self.rows(packages)
        self.results(rows, path=self.workspace / 'results')
        return self.select(self.change(path, text), rows).stdout.splitlines()

    def test_the_script_that_writes_types_from_the_api_documents_selects_the_tests_that_read_them_whole(self):
        self.assertEqual(sorted([*self.readers, self.schemas]),
                         self.selected(self.contracts + '/scripts/gen-api.ts', '{}', [self.contracts, *self.packages]))

    def test_another_file_of_the_contracts_selects_no_test_that_reads_the_documents(self):
        self.assertEqual(sorted([self.schemas]), self.selected(
            self.contracts + '/fixtures/new.json', '{}', [self.contracts, 'packages/pi-legion']))

    def test_only_a_removed_route_selects_the_tests_that_use_single_routes(self):
        whole = sorted([*self.readers, *self.go_change])
        every = sorted([*whole, self.checkout, *self.holders])
        for change, text, tests in (
            ('the route file is deleted', None, every),
            ('an operation is gone', self.row.replace('V1AndV2', 'OnlyV2'), every),
            ('its pattern is another', self.row.replace('"/issues"', '"/tasks"'), every),
            ('an operation is added', self.row + 'Method: http.MethodPost, Pattern: "/issues",\n', whole),
            ('an operation is edited', self.row.replace('old', 'new'), whole),
        ):
            with self.subTest(change=change):
                self.assertEqual(tests, self.selected(self.route, text, [self.api, self.census, *self.packages]))

    def test_only_a_route_file_that_goes_or_gets_a_new_name_is_a_removed_route(self):
        routes_removed = runpy.run_path(str(SCRIPT))['routes_removed']
        moved = 'dispatch/internal/api/issues/route_api_v2_notes+get.go'
        for path in (self.api + '/route_api_v2_issues+get_test.go', self.api + '/cases.go', moved):
            self.write(path, self.row)
        self.base = self.commit()
        heads = {'went': self.change(self.v1_route, None), 'went from the moved module': self.change(moved, None)}
        self.git('checkout', '-q', '--detach', self.base)
        self.git('mv', self.route, self.route.replace('issues+', 'tasks+'))
        heads['got a new name'] = self.commit()
        heads['was added'] = self.change(self.api + '/route_api_v2_tasks+get.go', self.row)
        heads['of a test lost its pattern'] = self.change(self.api + '/route_api_v2_issues+get_test.go', '')
        heads['of no route row lost its pattern'] = self.change(self.api + '/cases.go', '')
        for change, head in heads.items():
            with self.subTest(change=change), contextlib.chdir(self.root):
                self.assertEqual(change.startswith(('went', 'got')), routes_removed(self.base, head))

    def test_a_mount_that_leaves_the_list_or_a_pattern_that_changes_after_a_parameter_is_a_removed_route(self):
        routes_removed = runpy.run_path(str(SCRIPT))['routes_removed']
        mounts = 'packages/envoy/internal/dispatch/api/internal_mounts.go'
        mounted = ('var RUMForward = InternalMount{\n\tMethod:      http.MethodPost,\n'
                   '\tPattern:     core.InternalPrefix + "/rum/forward",\n\tDescription: "old",\n}\n\n'
                   'func internalMounts() []InternalMount { return []InternalMount{RUMForward} }\n')
        results = self.api + '/route_api_v1_issues_{key}_results+get.go'
        row = 'Method: http.MethodGet, Pattern: "/issues/{key}/results", Versions: routing.OnlyV1,\n'
        self.write(mounts, mounted)
        self.write(results, row)
        self.base = self.commit()
        for change, path, text, removed in (
            ('a mount leaves the list', mounts, mounted.replace('{RUMForward}', '{}'), True),
            ('the mounts file goes', mounts, None, True),
            ('a mount gets another pattern', mounts, mounted.replace('/rum/forward', '/rum/sent'), True),
            ('a pattern changes after its parameter', results, row.replace('/results', '/checks'), True),
            ('a mount joins the list', mounts, mounted.replace('{RUMForward}', '{RUMForward, Other}'), False),
            ("a mount's description changes", mounts, mounted.replace('"old"', '"new"'), False),
            ('a row after its parameter is edited', results, row + 'Description: "new",\n', False),
        ):
            with self.subTest(change=change), contextlib.chdir(self.root):
                self.assertEqual(removed, routes_removed(self.base, self.change(path, text)))

    def test_the_packages_that_name_the_documents_are_those_of_the_head(self):
        before, after = '//packages/envoy-client:before_test', '//packages/pi-legion:after_test'
        self.write('rules.json', json.dumps({
            label: {'kind': 'sh_test', 'size': 'small', 'data': [self.generated]} for label in (before, after)}))
        self.write('packages/envoy-client/BUILD.bazel')
        self.write('packages/pi-legion/BUILD.bazel', f'sh_test(data = ["{self.documents}", "{self.generated}"])')
        packages = [self.api, self.census, *self.packages, 'packages/envoy-client']
        self.assertEqual(sorted([*self.go_change, *self.tests, after]), self.selected(self.route, None, packages))

    def test_a_removed_route_that_no_test_would_notice_fails_selection(self):
        self.write('rules.json', '{}')
        rows = self.rows([self.api, self.census, *self.packages])
        self.results(rows, path=self.workspace / 'results')
        self.assertIn('No small test holds the API documents',
                      self.select(self.change(self.route, None), rows, fails=True).stderr)

    def test_a_removed_route_is_refused_where_no_file_names_a_target_of_the_documents(self):
        route_tests = runpy.run_path(str(SCRIPT))['route_tests']
        for named, unnamed in (((), f'{self.documents} or {self.generated}'),
                               ((self.generated,), self.documents), ((self.documents,), self.generated),
                               ((self.documents + '-v2', self.generated), self.documents)):
            head = self.change('packages/envoy-client/BUILD.bazel', f'sh_test(data = {json.dumps(named)})')
            with self.subTest(unnamed=unnamed), contextlib.chdir(self.root), \
                    self.assertRaisesRegex(SystemExit, f'^No BUILD or .bzl file names {unnamed}, so'):
                route_tests(head, {'packages/envoy-client': '100644'})

    def test_a_search_of_the_build_files_that_a_signal_ends_gives_no_list(self):
        build_files_naming = runpy.run_path(str(SCRIPT))['build_files_naming']
        self.write('bin/git', "#!/bin/sh\nprintf 'HEAD:packages/envoy-client/BUILD.bazel\\0'\nkill -9 $$\n")
        (self.root / 'bin/git').chmod(0o755)
        with unittest.mock.patch.dict(os.environ, PATH=f'{self.root / "bin"}:{os.environ["PATH"]}'), \
                self.assertRaises(subprocess.CalledProcessError):
            build_files_naming(self.documents, 'HEAD')

    def test_a_package_that_names_the_documents_through_a_bzl_file_is_found(self):
        self.write('macros/BUILD.bazel')
        self.write('macros/documents.bzl', 'DOCUMENTS = "//packages/contracts:api_generated"\n'
                   'def reading_test(name):\n    native.sh_test(name = name, data = [DOCUMENTS])\n'
                   'def other_test(name):\n    native.sh_test(name = name)\n'
                   'APPENDED = []\nAPPENDED.append(DOCUMENTS)\n'
                   'ADDED = []\nADDED += [DOCUMENTS]\n'
                   'FILLED = []\nfill(FILLED, **{"documents": DOCUMENTS})\n')
        lists = ('APPENDED', 'ADDED', 'FILLED')
        for name in lists:
            self.write(name + '/BUILD.bazel',
                       f'load("//macros:documents.bzl", "{name}")\nsh_test(name = "a", data = {name})\n')
        self.write('wrapper/BUILD.bazel')
        self.write('wrapper/wrapped.bzl', 'load("//macros:documents.bzl", _reading_test = "reading_test")\n'
                   'def wrapped_test(name):\n    _reading_test(name = name)\n')
        self.write('reader/BUILD.bazel', 'load("//wrapper:wrapped.bzl", "wrapped_test")\nwrapped_test(name = "a")\n')
        self.write('other/BUILD.bazel', 'load("//macros:documents.bzl", "other_test")\nother_test(name = "a")\n')
        selector, head = runpy.run_path(str(SCRIPT)), self.commit()
        with contextlib.chdir(self.root):
            self.assertEqual({'macros', 'packages/envoy-client', 'reader', 'wrapper', *lists},
                             selector['document_packages'](head, selector['tree_files'](head)[0]))

    def test_only_an_edit_of_the_documents_rule_in_the_build_file_changes_the_documents(self):
        selector = runpy.run_path(str(SCRIPT))
        inputs = selector['changed_inputs']
        build = 'filegroup(name = "api_documents", srcs = ["{}"])\nfilegroup(name = "other", srcs = ["{}"])\n'
        self.base = self.change(self.contracts + '/BUILD.bazel', build.format('a', 'a'))
        for documents, other, changed in (('b', 'a', {selector['API_DOCUMENT']}), ('a', 'b', set())):
            with self.subTest(documents=documents, other=other), contextlib.chdir(self.root):
                head = self.change(self.contracts + '/BUILD.bazel', build.format(documents, other))
                self.assertEqual(changed, inputs(self.base, head)[-3])

    def test_a_rename_of_a_test_that_the_document_rules_name_is_refused(self):
        for label in (*self.readers, self.checkout):
            with self.subTest(label=label):
                package = label[2:].partition(':')[0]
                self.results(self.rows([package]), path=self.workspace / 'results')
                rows = self.rows([package], without=label)
                self.results(rows, path='present')
                refused = self.select(self.change(package + '/edited', 'edited'), rows, fails=True)
                self.assertIn(f'Removed or renamed a required test that the selector names: {label}\n', refused.stderr)

    def test_a_label_that_related_tests_does_not_name_is_refused(self):
        labels_in = runpy.run_path(str(SCRIPT))['labels_in']
        with self.assertRaisesRegex(SystemExit, '//pkg:unnamed_test'):
            labels_in({'pkg': {'unnamed_test'}}, {'pkg': '100644'})


if __name__ == '__main__':
    unittest.main()
