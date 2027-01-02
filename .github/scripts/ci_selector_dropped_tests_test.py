"""The tests that a rule of the selector names for a change, and a change that removes, renames or shrinks one of them."""
import json
import unittest

from ci_selector_guards_test import QUERY_BAZEL, RequiredFixture, selector_text


class DroppedRequiredTest(RequiredFixture):
    def test_census_inputs_select_only_the_census_part_from_its_package(self):
        api = 'packages/envoy/internal/dispatch/api'
        census = api + '/tests/issues'
        target = f'//{census}:issue_key_census_test'
        listed = {
            'packages/envoy/internal/dispatch/workflowstore/task_import.go',
            'packages/envoy/dispatchwire/report/task_workflow.go',
            'packages/envoy/internal/cipher/wire/wire.go',
            'packages/envoy/internal/dispatch/model/actor.go',
        }
        probes = {
            f'{api}/route_api_v2_issues_{{key}}_tasks_{{task}}_release_open+post.go': True,
            f'{api}/testdata/issue_key_census.txt': True,
            f'{api}/core/issue_patch.go': True,
            f'{api}/apitest/testserver/routes_v2_tour_fixtures.go': True,
            **dict.fromkeys(sorted(listed), True),
            f'{census}/issue_key_census_test.go': True,
            f'{api}/tests/parts.bzl': True,
            f'{api}/tests/rest/actor_wire_test.go': False,
            'packages/envoy/internal/dispatch/processes/run.go': False,
            'packages/envoy/cmd/listener/main.go': False,
        }
        packages = {path: path.rpartition('/')[0].removesuffix('/testdata') for path in probes}
        rules = {package: [['go_test', 'own_test', []]] for package in packages.values()}
        rules[census] = [['go_test', 'own_test', []], ['go_test', 'issue_key_census_test', []],
                         ['sh_test', 'other_small_test', []]]
        rules['scripts'] = [['sh_test', 'broker_role_inputs_test', []], ['sh_test', 'dispatch_broker_role_test', []]]
        for path, package in packages.items():
            self.write(package + '/BUILD.bazel')
            self.write(path)
        self.write(census + '/BUILD.bazel')
        self.write(api + '/testdata/issue_key_census_inputs.txt',
                   '# The packages\n\n' + ''.join(path.rpartition('/')[0] + '\n' for path in sorted(listed)))
        self.query_bazel(rules)
        self.base = self.commit()
        heads = {}
        for path in probes:
            self.git('checkout', '-q', '--detach', self.base)
            self.write(path, 'changed\n')
            heads[path] = self.commit()
        for path, selected in probes.items():
            with self.subTest(path=path):
                package = packages[path]
                self.git('checkout', '-q', '--detach', heads[path])
                workspace = self.comparison('')
                try:
                    labels = self.select(heads[path]).stdout.splitlines()
                finally:
                    self.git('worktree', 'remove', '--force', str(workspace))
                self.assertIn(f'//{package}:own_test', labels)
                self.assertEqual(selected, target in labels)
                if package != census:
                    self.assertNotIn(f'//{census}:other_small_test', labels)

    def test_a_change_below_the_stores_migrations_selects_the_tests_that_read_them(self):
        store, server = 'packages/envoy/internal/dispatch/store', 'packages/envoy/cmd/dispatch'
        issues = 'packages/envoy/internal/dispatch/api/tests/issues'
        readers = [f'//{server}:dispatch_previous_schema_test', f'//{issues}:source_guards_test']
        rules = {store: [['go_test', 'own_test', []]],
                 server: [['go_test', 'own_test', []], ['sh_test', 'dispatch_previous_schema_test', []]],
                 issues: [['go_test', 'own_test', []], ['go_test', 'issue_key_census_test', []],
                          ['go_test', 'source_guards_test', []]]}
        merged = f'{store}/migrations/0001_first.up.sql'
        cases = (
            ('A', f'{store}/migrations/0002_second.up.sql', readers),
            ('A', f'{store}/migrations/0002_second.down.sql', readers),
            ('M', merged, readers),
            ('D', merged, readers),
            ('M', f'{store}/store.go', []),
            ('M', f'{store}/migrations_written_once_test.go', []),
            ('M', f'{store}/testdata/lock_form_migrations.txt', []),
            ('A', f'{store}/testdata/lock_form_migrations.d/0002_second.up.sql', []),
        )
        for package in rules:
            self.write(package + '/BUILD.bazel')
        for path in {path for status, path, _ in cases if status != 'A'}:
            self.write(path)
        self.query_bazel(rules)
        self.base = self.commit()
        heads = []
        for status, path, _ in cases:
            self.git('checkout', '-q', '--detach', self.base)
            if status == 'D':
                (self.root / path).unlink()
            else:
                self.write(path, 'changed')
            heads.append(self.commit())
        self.comparison('')
        for (status, path, expected), head in zip(cases, heads):
            with self.subTest(status=status, path=path):
                self.git('checkout', '-q', '--detach', head)
                labels = self.select(head).stdout.splitlines()
                self.assertEqual(expected, [label for label in labels if label.startswith((f'//{server}:', f'//{issues}:'))])
                self.assertIn(f'//{store}:own_test', labels)

    def test_a_change_of_a_declaration_selects_the_test_of_another_package_that_reads_it(self):
        client, toolspec = 'packages/envoy-client', 'packages/envoy/internal/dispatch/toolspec'
        rules = {toolspec: [['sh_test', 'toolspec_test', []]], client: [['sh_test', 'bun_test_dispatch', []]]}
        cases = (('dispatch_tool_dispatch_pin_generated.go', True), ('dispatch_tools.go', False))
        for package in rules:
            self.write(package + '/BUILD.bazel')
        self.query_bazel(rules)
        self.base = self.commit()
        heads = []
        for path, _ in cases:
            self.git('checkout', '-q', '--detach', self.base)
            self.write(f'{toolspec}/{path}', 'changed')
            heads.append(self.commit())
        self.comparison('')
        for (path, selected), head in zip(cases, heads):
            with self.subTest(path=path):
                self.git('checkout', '-q', '--detach', head)
                labels = self.select(head).stdout.splitlines()
                self.assertIn(f'//{toolspec}:toolspec_test', labels)
                self.assertEqual(selected, f'//{client}:bun_test_dispatch' in labels)

    def test_a_change_of_a_server_file_or_of_its_build_file_selects_the_tests_that_the_selector_names_for_it(self):
        dispatch, client = 'packages/envoy/internal/dispatch', 'packages/envoy-client'
        api, asof = dispatch + '/api', dispatch + '/asof'
        rules = {api: [['go_test', 'own_test', []]], asof: [['go_test', 'own_test', []]],
                 api + '/tests/issues': [['go_test', 'issue_key_census_test', []]],
                 client: [['sh_test', 'own_test', []], ['sh_test', 'bun_test_dispatch', []]],
                 'scripts': [['sh_test', 'check_biome_tree_dispatch_server', []]],
                 '': [['sh_test', 'ci_selector_server_files_test', []], ['sh_test', 'other_test', []]]}
        cases = {f'{asof}/testdata/absent-fields.json': (asof, [f'//{client}:bun_test_dispatch']),
                 f'{asof}/testdata/bind-statements.txt': (asof, []),
                 f'{asof}/BUILD.bazel': (asof, ['//:ci_selector_server_files_test', '//:gazelle_test']),
                 f'{api}/testdata/main-answer-shapes/README.md': (api, [])}
        for package in rules:
            self.write(f'{package}/BUILD.bazel'.lstrip('/'))
        for path in cases:
            self.write(path)
        self.query_bazel(rules)
        self.base = self.commit()
        heads = []
        for path in cases:
            self.git('checkout', '-q', '--detach', self.base)
            self.write(path, 'changed')
            heads.append(self.commit())
        self.comparison('')
        for (path, (package, expected)), head in zip(cases.items(), heads):
            with self.subTest(path=path):
                self.git('checkout', '-q', '--detach', head)
                labels = self.select(head).stdout.splitlines()
                self.assertEqual(expected, [label for label in labels if label.startswith((f'//{client}:', '//:'))])
                self.assertIn(f'//{package}:own_test', labels)

    def test_a_change_of_envoys_go_files_selects_the_tests_that_read_the_whole_module(self):
        envoy = 'packages/envoy'
        readers = {
            envoy + '/internal/dispatch/pgchannels': 'pgchannels_test',
            envoy + '/internal/lastseqfault/window/faultcases': 'faultcases_test',
            envoy + '/internal/orbitimports': 'orbitimports_test',
            envoy + '/internal/textcheck': 'textcheck_test',
            envoy + '/natslayout/verify': 'verify_test',
        }
        checks = [f'//{package}:{name}' for package, name in readers.items()]
        processes, store = envoy + '/internal/dispatch/processes', envoy + '/internal/dispatch/store'
        rules = {**{package: [['go_test', 'own_test', []], ['go_test', name, []]] for package, name in readers.items()},
                 **{package: [['go_test', 'own_test', []]] for package in (processes, store, envoy + '/cmd/listener')}}
        cases = {
            f'{processes}/deregistration_testhooks.go': checks,
            f'{processes}/deregistration_test.go': checks,
            f'{envoy}/cmd/listener/main.go': checks,
            f'{store}/migrations/0002_second.up.sql': checks[:1],
            f'{store}/testdata/older_migrations.txt': [],
        }
        for package in rules:
            self.write(package + '/BUILD.bazel')
        self.query_bazel(rules)
        self.base = self.commit()
        heads = {}
        for path in cases:
            self.git('checkout', '-q', '--detach', self.base)
            self.write(path, 'changed')
            heads[path] = self.commit()
        self.comparison('')
        for path, expected in cases.items():
            with self.subTest(path=path):
                self.git('checkout', '-q', '--detach', heads[path])
                labels = self.select(heads[path]).stdout.splitlines()
                packages = tuple(f'//{package}:' for package in readers)
                self.assertEqual(expected, [label for label in labels if label.startswith(packages)])

    ENVOYS, OWN = 'packages/envoy/internal/dispatch', 'dispatch/internal'

    def write_dispatch(self, tree):
        """Packages of Dispatch in tree that the selector names, beside those of Envoy's module that read them."""
        envoy = 'packages/envoy'
        names = {
            tree + '/api/core': [], tree + '/going': [], tree + '/store': [],
            tree + '/architecture/notes': ['notes_front_matter_test'],
            tree + '/api/tests/issues': ['issue_key_census_test', 'source_guards_test'],
            tree + '/api/tests/routes': ['no_database_test'],
            tree + '/api/tests/sight': [f'{world}_walk_{part}_test' for world in ('sight', 'limited') for part in range(1, 13)],
            tree + '/legion/fencemodel': ['formal_model_dispatch_fence'],
            tree + '/pgchannels': ['pgchannels_test'],
            envoy + '/checks/dead-code': ['deadcode_test', 'unused_test'],
            envoy + '/checks/subject-order': ['subject_order_test'],
            envoy + '/internal/textcheck': ['textcheck_test'],
            envoy + '/scripts': ['airlock_mutants_apply_part_1_test'],
            'docs/site': ['broker_reference_test', 'broker_refusals_test'],
        }
        self.query_bazel({package: [['go_test', name, []] for name in ('own_test', *tests)] for package, tests in names.items()})
        for package in (*names, tree, envoy):
            self.write(package + '/BUILD.bazel')
        if tree == self.OWN:
            self.write(tree + '/go.mod', 'module example.com/dispatch\n')
        module = '../../dispatch/internal' if tree == self.OWN else './internal/dispatch'
        self.write(tree + '/going/testdata/mutants/one.patch',
                   f'# package: {module}/going/checks/\n--- a/{tree}/going/named.go\n+++ b/{tree}/going/named.go\n')
        for path in ('api/core/reads.go', 'going/named.go', 'going/unnamed.go', 'going/checks/only_test.go',
                     'pgchannels/channels_test.go', 'store/migrations/0001_first.up.sql'):
            self.write(f'{tree}/{path}')
        self.write(f'{tree}/api/testdata/issue_key_census_inputs.txt', f'{tree}/going\n')
        self.write('.dispatch/architecture/envoy.md')

    def test_a_change_in_dispatchs_module_selects_what_it_selects_in_envoys(self):
        cases = {
            ('api/core/reads.go', 'required'): ('api/tests/sight:sight_walk_12_test', 'api/tests/routes:no_database_test',
                                                'legion/fencemodel:formal_model_dispatch_fence',
                                                'pgchannels:pgchannels_test', 'api/tests/issues:issue_key_census_test'),
            ('api/core/reads.go', 'larger'): ('api/tests/routes:own_test',),
            ('going/named.go', 'required'): ('pgchannels:pgchannels_test', 'api/tests/issues:issue_key_census_test'),
            ('going/unnamed.go', 'required'): ('pgchannels:pgchannels_test',),
            ('going/checks/only_test.go', 'required'): ('pgchannels:pgchannels_test',),
            ('store/migrations/0001_first.up.sql', 'required'): ('api/tests/issues:source_guards_test',),
            ('.dispatch/architecture/envoy.md', 'required'): ('architecture/notes:notes_front_matter_test',),
        }
        selected = {}
        for tree in (self.ENVOYS, self.OWN):
            self.write_dispatch(tree)
            self.base = self.commit()
            heads = {}
            for path, _ in cases:
                self.git('checkout', '-q', '--detach', self.base)
                if path == 'going/checks/only_test.go':
                    (self.root / tree / path).unlink()
                else:
                    self.write(path if path.startswith('.dispatch/') else f'{tree}/{path}', 'changed')
                heads[path] = self.commit()
            workspace = self.comparison('')
            for path, mode in cases:
                self.git('checkout', '-qf', '--detach', heads[path])
                labels = self.select(heads[path], mode=(mode,)).stdout.splitlines()
                selected[tree, path, mode] = {label.replace(f'//{tree}/', '//') for label in labels}
            self.git('worktree', 'remove', '--force', str(workspace))
            self.git('checkout', '-qf', '--detach', self.base)
            self.git('rm', '-qr', tree)
        mutants = '//packages/envoy/scripts:airlock_mutants_apply_part_1_test'
        for (path, mode), named in cases.items():
            with self.subTest(path=path, mode=mode):
                labels = selected[self.ENVOYS, path, mode]
                vets = mode == 'required' and not path.startswith('.dispatch/')
                own_vets = {f'//{self.OWN}:go_vet_darwin', f'//{self.OWN}:go_vet_linux'} if vets else set()
                self.assertEqual(labels | own_vets, selected[self.OWN, path, mode])
                self.assertLessEqual({f'//{label}' for label in named}, labels)
                if mode == 'required' and path.startswith('going/'):
                    self.assertEqual(path != 'going/unnamed.go', mutants in labels)
                    self.assertLessEqual({'//packages/envoy:go_vet_linux', '//packages/envoy/checks/dead-code:unused_test',
                                          '//packages/envoy/checks/subject-order:subject_order_test'}, labels)

    def test_a_package_that_moves_to_dispatchs_module_takes_its_named_test_along(self):
        self.check_move(self.ENVOYS + '/pgchannels', self.OWN + '/pgchannels', 'pgchannels_test', self.OWN)

    def test_a_shared_package_that_moves_to_the_root_takes_its_named_test_along(self):
        self.check_move('packages/envoy/internal/textcheck', 'internal/textcheck', 'textcheck_test', 'internal')

    def check_move(self, old, new, test, vetted):
        self.write_dispatch(self.ENVOYS)
        self.write(old + '/code.go')
        self.base = self.commit()
        named = f'//{old}:{test}'
        cases = (
            ('moved', ['own_test', test], None),
            ('moved without its test', ['own_test'], 'Removed or renamed a required test that the selector names: '
                                                     f'{named}, now //{new}:{test}'),
            ('deleted', None, f'The change removes the package of {named}'),
        )
        heads = {}
        for case, tests, _ in cases:
            self.git('checkout', '-q', '--detach', self.base)
            rules = json.loads((self.root / 'bazel-rules.fixture').read_text())
            del rules[old]
            if tests:
                if vetted == self.OWN:
                    self.write(self.OWN + '/go.mod', 'module example.com/dispatch\n')
                self.write(vetted + '/BUILD.bazel')
                self.git('mv', old, new)
                rules[new] = [['go_test', name, []] for name in tests]
            else:
                self.git('rm', '-qr', old)
            self.query_bazel(rules)
            heads[case] = self.commit()
        workspace = self.comparison('')
        for case, _, refusal in cases:
            with self.subTest(case=case):
                self.git('checkout', '-qf', '--detach', heads[case])
                result = self.select(heads[case], fails=bool(refusal))
                if refusal:
                    self.assertIn(refusal, result.stderr)
                    continue
                labels = set(result.stdout.splitlines())
                self.assertLessEqual({f'//{new}:own_test', f'//{new}:{test}', f'//{vetted}:go_vet_linux',
                                      '//packages/envoy:go_vet_linux'}, labels)
                self.assertNotIn(named, labels)
                self.assertNotIn('Removed or renamed', result.stderr)
        with self.subTest(case='moved back'):
            self.git('worktree', 'remove', '--force', str(workspace))
            self.base, head = heads['moved'], self.base
            self.comparison('')
            self.git('checkout', '-qf', '--detach', head)
            labels = self.select(head).stdout.splitlines()
            self.assertIn(named, labels)
            self.assertEqual([], [label for label in labels if label.startswith(f'//{vetted}')])

    def test_a_test_of_a_package_at_both_places_cannot_be_dropped(self):
        for tree, other in ((self.ENVOYS, self.OWN), (self.OWN, self.ENVOYS)):
            with self.subTest(tree=tree):
                for package in (tree, other):
                    self.write(package + '/BUILD.bazel')
                rules = {tree: [['go_test', 'layout_test', []]], other: [['go_test', 'other_test', []]]}
                self.query_bazel(rules)
                self.base = self.commit()
                self.write(tree + '/BUILD.bazel', 'changed')
                self.query_bazel(rules | {tree: [['go_test', 'layout_test', ['manual']]]})
                head = self.commit()
                workspace = self.comparison('')
                self.assertIn(f'Required test is no longer small and nonmanual: //{tree}:layout_test\n',
                              self.select(head, fails=True).stderr)
                self.git('worktree', 'remove', '--force', str(workspace))

    def test_renaming_the_test_of_the_previous_release_is_refused_even_when_no_migration_changed(self):
        server = 'packages/envoy/cmd/dispatch'
        scripts = [['sh_test', 'broker_role_inputs_test', []], ['sh_test', 'proof_selection_test', []]]
        self.write(server + '/BUILD.bazel')
        self.query_bazel({'scripts': scripts, server: [['sh_test', 'dispatch_previous_schema_test', []]]})
        self.base = self.commit()
        self.write(server + '/BUILD.bazel', 'changed')
        self.query_bazel({'scripts': scripts, server: [['sh_test', 'renamed_test', []]]})
        head = self.commit()
        self.comparison('')
        self.assertIn('Removed or renamed a required test that the selector names: '
                      f'//{server}:dispatch_previous_schema_test\n', self.select(head, fails=True).stderr)

    def test_a_change_of_the_api_selects_each_part_of_the_sight_walk(self):
        api = 'packages/envoy/internal/dispatch/api'
        sight = api + '/tests/sight'
        names = [f'{world}_walk_{part}_test' for world in ('sight', 'limited') for part in range(1, 13)]
        parts = sorted(f'//{sight}:{name}' for name in names)
        probes = {
            f'{api}/graph/route_api_v2_references+get.go': parts,
            f'{api}/graph/reference_graph_reads.go': parts,
            f'{api}/events.go': parts,
            f'{api}/tests/graph/references_test.go': [],
            'packages/envoy/internal/dispatch/processes/run.go': [],
        }
        packages = {path: path.rpartition('/')[0] for path in probes}
        rules = {package: [['go_test', 'own_test', []]] for package in packages.values()}
        listed = [['go_test', name, []] for name in ('own_test', *names)]
        issues = api + '/tests/issues'
        for path in (*probes, *(f'{package}/BUILD.bazel' for package in (*rules, sight, issues))):
            self.write(path)
        census = {issues: [['go_test', 'issue_key_census_test', []]]}
        self.query_bazel(rules | census | {sight: listed})
        self.base = self.commit()
        heads = {}
        for path in probes:
            self.git('checkout', '-q', '--detach', self.base)
            self.write(path, 'changed')
            heads[path] = self.commit()
        self.git('checkout', '-q', '--detach', self.base)
        self.query_bazel(rules | census | {sight: [rule for rule in listed if rule[1] != names[6]]})
        lacks = self.commit()
        self.write(f'{api}/events.go', 'changed')
        lost = self.commit()
        workspace = self.comparison('')
        for path, expected in probes.items():
            with self.subTest(path=path):
                self.git('checkout', '-q', '--detach', heads[path])
                labels = self.select(heads[path]).stdout.splitlines()
                self.assertEqual(expected, [label for label in labels if label.startswith(f'//{sight}:')])
                self.assertIn(f'//{packages[path]}:own_test', labels)
        self.git('checkout', '-q', '--detach', lost)
        for base, message in ((self.base, 'Removed or renamed a required test that the selector names: '),
                              (lacks, 'Bazel lists no small nonmanual test at ')):
            with self.subTest(part_missing=message):
                self.git('-C', str(workspace), 'checkout', '-q', '--detach', base)
                self.base = base
                self.assertIn(f'{message}//{sight}:{names[6]}\n', self.select(lost, fails=True).stderr)

    def test_a_change_of_an_api_package_takes_the_larger_tests_of_its_subject_in_a_larger_run_alone(self):
        api = 'packages/envoy/internal/dispatch/api'
        names = ('closes', 'conversations', 'issuelists', 'issues', 'issuestate', 'projects', 'routes')
        rules = {f'{api}/tests/{name}': [['go_test', f'{name}_test', []]] for name in names}
        rules[f'{api}/tests/issues'].append(['go_test', 'issue_key_census_test', []])
        rules[f'{api}/tests/routes'].append(['go_test', 'no_database_test', []])
        cases = {'conversations': ['conversations'], 'core': ['routes'],
                 'issues/issuekit': ['closes', 'issuelists', 'issues', 'issuestate', 'projects']}
        for package in (*rules, *(f'{api}/{package}' for package in cases)):
            self.write(package + '/BUILD.bazel')
        self.query_bazel(rules)
        self.base = self.commit()
        heads = {}
        for package in cases:
            self.git('checkout', '-q', '--detach', self.base)
            self.write(f'{api}/{package}/route.go')
            heads[package] = self.commit()
        self.comparison('')
        for package, tests in cases.items():
            for mode, expected in (('larger', tests), ('required', []), ('medium', [])):
                with self.subTest(package=package, mode=mode):
                    self.git('checkout', '-q', '--detach', heads[package])
                    labels = self.select(heads[package], mode=(mode,)).stdout.splitlines()
                    self.assertEqual(expected, [name for name in names if f'//{api}/tests/{name}:{name}_test' in labels])

    def test_a_census_part_that_bazel_does_not_list_fails_the_selection(self):
        api = 'packages/envoy/internal/dispatch/api'
        census = api + '/tests/issues'
        target = f'//{census}:issue_key_census_test'
        for package in (api, api + '/tests', census):
            self.write(package + '/BUILD.bazel')
        start = self.commit()
        listed = [['go_test', 'issue_key_census_test', []], ['go_test', 'own_test', []]]
        cases = {
            'listed': (listed, listed, api + '/route.go', False, True),
            'manual': (listed, [['go_test', 'issue_key_census_test', ['manual']]], api + '/route.go', False, False),
            'renamed': (listed, [['go_test', 'issue_key_census_renamed_test', []]], api + '/route.go', False, False),
            'never listed': ([], [['go_test', 'own_test', []]], api + '/route.go', False, False),
            'package removed': (listed, listed, api + '/route.go', True, False),
            'package removed alone': (listed, listed, None, True, False),
            'part dropped in its package': (listed, [['go_test', 'own_test', []]], census + '/BUILD.bazel',
                                            False, False),
        }
        commits = {}
        for name, (before, after, change, remove, _) in cases.items():
            self.git('checkout', '-q', '--detach', start)
            self.query_bazel({census: before})
            base = self.commit()
            self.query_bazel({census: after})
            if change:
                self.write(change, name)
            if remove:
                (self.root / census / 'BUILD.bazel').unlink()
            commits[name] = base, self.commit()
        for name, (*_, passes) in cases.items():
            with self.subTest(case=name):
                self.base, head = commits[name]
                self.git('checkout', '-q', '--detach', head)
                workspace = self.comparison('')
                try:
                    result = self.select(head, fails=not passes)
                finally:
                    self.git('worktree', 'remove', '--force', str(workspace))
                if passes:
                    self.assertIn(target, result.stdout.splitlines())
                else:
                    self.assertIn(census, result.stderr)

    def test_an_approved_demotion_of_the_census_part_passes_without_it(self):
        api = 'packages/envoy/internal/dispatch/api'
        census = api + '/tests/issues'
        target = f'//{census}:issue_key_census_test'
        for package in (api, census):
            self.write(package + '/BUILD.bazel')
        self.write('.github/scripts/ci-required.py',
                   selector_text().replace('DEMOTION_EXCEPTIONS = ', f'DEMOTION_EXCEPTIONS = {{{target!r}}} | '))
        self.query_bazel({census: [['go_test', 'issue_key_census_test', []]]})
        self.base = self.commit()
        self.query_bazel({census: [['go_test', 'issue_key_census_test', ['manual']]]})
        self.write(api + '/route.go')
        head = self.commit()
        self.comparison('')
        self.assertNotIn(target, self.select(head).stdout.splitlines())

    def test_a_change_that_selects_the_census_fails_without_its_package(self):
        api = 'packages/envoy/internal/dispatch/api'
        self.write(api + '/BUILD.bazel')
        self.query_bazel({api: [['go_test', 'own_test', []]]})
        self.base = self.commit()
        self.write(api + '/route.go', 'changed')
        head = self.commit()
        self.comparison('')
        result = self.select(head, fails=True)
        self.assertIn(f"No BUILD file for test package '{api}/tests/issues'", result.stderr)

    def test_a_fence_model_that_bazel_does_not_list_fails_the_selection(self):
        fence = 'packages/envoy/internal/dispatch/legion/fencemodel'
        target = f'//{fence}:formal_model_dispatch_fence'
        for package in (fence, 'tests/models'):
            self.write(package + '/BUILD.bazel')
        self.query_bazel({
            fence: [['sh_test', 'other_test', []]],
            'tests/models': [['sh_test', 'model_test', []]],
            'scripts': [['sh_test', 'check_biome_tree_rest', []]],
        })
        self.base = self.commit()
        self.write('tests/models/manifest.json', 'changed')
        head = self.commit()
        self.comparison('')
        result = self.select(head, fails=True)
        self.assertIn(f'Bazel lists no small nonmanual test at {target}', result.stderr)

    def remove_the_broker_package(self, excepted):
        site, config = 'docs/site', 'packages/envoy/internal/cipher/config'
        checks = [f'//{site}:broker_reference_test', f'//{site}:broker_refusals_test']
        exceptions = '{' + ', '.join(repr(label) for label in excepted) + '} | '
        self.write('.github/scripts/ci-required.py',
                   selector_text().replace('DEMOTION_EXCEPTIONS = ', 'DEMOTION_EXCEPTIONS = ' + exceptions))
        for package in (site, config):
            self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write(config + '/config.go')
        (self.root / site / 'BUILD.bazel').unlink()
        head = self.commit()
        builds = f'source file //:BUILD.bazel\nsource file //{config}:BUILD.bazel\n'
        tests = ''.join(f'sh_test rule {label}\n' for label in checks)
        self.comparison(builds + f'source file //{site}:BUILD.bazel\n' + tests)
        return checks, self.select(head, builds, fails=len(excepted) < len(checks))

    def test_an_exception_on_the_base_lets_a_change_remove_the_package_of_that_selected_test(self):
        checks, rejected = self.remove_the_broker_package(['//docs/site:broker_reference_test'])
        self.assertIn(f'The change removes the package of {checks[1]}\n', rejected.stderr)
        self.assertNotIn(f'removes the package of {checks[0]}', rejected.stderr)

    def test_exceptions_on_the_base_let_a_change_remove_the_package_of_all_its_selected_tests(self):
        checks, result = self.remove_the_broker_package(['//docs/site:broker_reference_test',
                                                         '//docs/site:broker_refusals_test'])
        for label in checks:
            self.assertIn(f'Approved change to required test: {label}\n', result.stderr)
        self.assertNotIn('removes the package of', result.stderr)

    def query_bazel(self, rules):
        self.write('bazel', QUERY_BAZEL)
        (self.root / 'bazel').chmod(0o755)
        self.write('bazel-rules.fixture', json.dumps(rules))

    def test_a_guide_change_that_removes_the_scripts_package_fails(self):
        target = '//scripts:bun_test_semantic_line_breaks_guides'
        self.results(f'source file //scripts:BUILD\nbun_test rule {target}\nbun_test rule //scripts:other',
                     path='script_tests')
        self.write('CONTRIBUTING.md')
        self.base = self.commit()
        for path in ('script_tests', 'present'):
            self.results('source file //scripts:BUILD\nbun_test rule //scripts:other', path=path)
        self.write('CONTRIBUTING.md', 'changed')
        (self.root / 'scripts/BUILD').unlink()
        removed = self.commit()
        root = 'source file //:BUILD.bazel\nsh_test rule //:unit'
        self.comparison(root)
        removes = f'The change removes the package of //scripts:broker_role_inputs_test, {target}\n'
        self.assertIn(removes, self.select(removed, root, fails=True).stderr)


if __name__ == '__main__':
    unittest.main()
