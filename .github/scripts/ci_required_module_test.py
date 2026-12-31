from ci_required_test import RequiredFixture

VETS = ['//packages/daemon:go_vet_darwin', '//packages/daemon:go_vet_e2e',
        '//packages/envoy/infra:go_vet_darwin', '//packages/envoy/infra:go_vet_live',
        '//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux']
GUARDS = ['//bazel/go:check_go_mod_tidy', '//bazel/go:check_go_nested_modules']
GAZELLE = '//:gazelle_test'


class ModuleInputsTest(RequiredFixture):
    def test_module_files_select_only_the_small_guards_outside_changed_packages(self):
        inputs = ('go.mod', 'go.sum', 'other/nested/go.mod', 'other/go.sum')
        rows = 'source file //:BUILD.bazel\n'
        comparison = self.comparison(rows)
        self.env['WORKSPACE_GUARD_SIZE'] = 'small'
        for path in (*inputs, 'other/go.mod.bak'):
            for operation in ('add', 'change', 'delete'):
                with self.subTest(path=path, operation=operation):
                    if operation == 'delete':
                        (self.root / path).unlink()
                    else:
                        self.write(path, operation)
                    self.git('add', '-A', '--', path)
                    self.git('commit', '-qm', 'fixture')
                    head = self.git('rev-parse', 'HEAD')
                    related = path in inputs
                    for mode, size in (('required', '^small$'), ('larger', '^(medium|large|enormous)$')):
                        selected = related and mode == 'required'
                        result = self.select(head, rows, mode=(mode,))
                        expected = [GAZELLE, *GUARDS] if selected else []
                        if path in ('go.mod', 'go.sum') and mode == 'required':
                            expected += VETS
                        self.assertEqual(expected, result.stdout.splitlines())
                        query = (self.root / 'query').read_text()
                        for guard in GUARDS:
                            self.assertEqual(related, guard in query)
                        self.assertIn(f'attr(size, "{size}"', query)
                        self.assertNotIn('//bazel/go:*', query)
                        self.assertNotIn('//...', query)
                    self.git('-C', str(comparison), 'checkout', '-q', '--detach', head)
                    self.base = head


class RootModuleTest(RequiredFixture):
    NATIVE = [tree for tree in ('packages/envoy/alerts/check', 'scripts/nats-census', 'tools') for _ in ('list', 'vet')]
    ROWS = 'source file //:BUILD.bazel\n'
    SCRIPTS = 'source file //scripts:BUILD\n'

    def setUp(self):
        super().setUp()
        self.write('go.mod', 'module example\n\ngo 1.30.2\n')
        self.write('go.sum')
        self.write('scripts/red-at-base/go.mod')
        for path in ('packages/daemon/main.go', 'packages/envoy/main.go', 'packages/envoy/infra/main.go',
                     'packages/envoy/alerts/check/main.go', 'scripts/red-at-base/main.go',
                     'scripts/nats-census/main.go', 'tools/main.go', 'docs/testdata/one.go', 'scripts/e2e/lib/auth.go',
                     'packages/envoy-client/test/fixtures/ci-report/case.go',
                     'packages/pi-legion/scripts/skill-scenarios/one/main.go'):
            self.write(path)
        self.base = self.commit()
        self.env['WORKSPACE_GUARD_SIZE'] = 'small'

    def native_vets(self, log):
        lines = log.read_text().splitlines() if log.exists() else []
        return [line.split(' ')[0].removeprefix(f'{self.root}/') for line in lines]

    def selected(self, head, rows):
        self.comparison(rows)
        log = self.stub_go()
        return self.select(head, rows).stdout.splitlines(), self.native_vets(log)

    def test_a_dependency_change_vets_every_tree_of_the_root_module(self):
        self.write('go.sum', 'raised')
        self.assertEqual(([GAZELLE, *GUARDS, *VETS], self.NATIVE),
                         self.selected(self.commit(), self.ROWS))
        self.assertEqual({'go1.30.2'}, {line.split(' ')[3] for line in (self.root / 'go.log').read_text().splitlines()})

    def test_a_change_vets_only_its_own_tree_of_the_root_module(self):
        comparison = self.comparison(self.ROWS)
        log = self.stub_go()
        for path, labels, calls in (('tools/main.go', [GAZELLE], ['tools', 'tools']),
                                    ('packages/envoy/main.go', [GAZELLE, *VETS[4:]], []),
                                    ('scripts/nats-census/main.go', [GAZELLE],
                                     ['scripts/nats-census', 'scripts/nats-census']),
                                    ('scripts/e2e/lib/auth.go', [GAZELLE], []),
                                    ('docs/folder.go/README.md', [], [])):
            with self.subTest(path=path):
                self.base = self.git('rev-parse', 'HEAD')
                self.git('-C', str(comparison), 'checkout', '-q', '--detach', self.base)
                self.write(path, 'changed')
                self.git('add', path)
                self.git('commit', '-qm', 'fixture')
                rows = self.SCRIPTS if path.startswith('scripts/') else self.ROWS
                self.results(rows, path=comparison / 'results')
                log.write_text('')
                result = self.select(self.git('rev-parse', 'HEAD'), rows)
                self.assertEqual(labels, result.stdout.splitlines())
                self.assertEqual(calls, self.native_vets(log))

    def test_a_new_module_cannot_take_trees_out_of_the_root_module(self):
        comparison = self.comparison(self.ROWS)
        log = self.stub_go()
        for module, rows in (('scripts', self.SCRIPTS), ('docs', self.ROWS), ('packages/envoy', self.ROWS)):
            with self.subTest(module=module):
                self.write(f'{module}/go.mod')
                self.git('add', f'{module}/go.mod')
                self.git('commit', '-qm', 'fixture')
                self.results(rows, path=comparison / 'results')
                result = self.select(self.git('rev-parse', 'HEAD'), rows, fails=True)
                self.assertIn(f'{module!r} needs vet coverage in the base selector first', result.stderr)
                self.assertFalse(log.exists())
            self.git('reset', '-q', '--hard', self.base)

    def test_a_native_vet_checks_the_manifest_that_go_reads(self):
        self.write('manifest')
        (self.root / 'packages/envoy/alerts/go.mod').symlink_to('../../../manifest')
        self.base = self.commit()
        self.write('packages/envoy/alerts/check/main.go', 'changed')
        head = self.commit()
        self.comparison(self.ROWS)
        log = self.stub_go()
        result = self.select(head, self.ROWS, fails=True)
        self.assertIn('Symlink in native vet path: packages/envoy/alerts/go.mod', result.stderr)
        self.assertFalse(log.exists())

    def test_a_new_go_tree_of_the_root_module_needs_vet_coverage_first(self):
        self.write('dispatch/line\nbreak.go')
        head = self.commit()
        self.comparison(self.ROWS)
        log = self.stub_go()
        result = self.select(head, self.ROWS, fails=True)
        self.assertIn('needs vet coverage in the base selector first: ' + repr('dispatch/line\nbreak.go'), result.stderr)
        self.assertFalse(log.exists())
