import ast
import contextlib
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).absolute().with_name('ci-required.py')
OPENAPI_ROWS = ''.join(f'{kind} //packages/envoy/cmd/dispatch:{name}\n' for kind, name in (
    ('source file', 'BUILD.bazel'), ('sh_test rule', 'openapi_check'), ('sh_test rule', 'openapi_hooks_check'),
    ('sh_test rule', 'dispatch_production_build_test')))


def assigned(text, name, value):
    nodes = [node for node in ast.parse(text).body if isinstance(node, ast.Assign) and
             [getattr(target, 'id', None) for target in node.targets] == [name]]
    if len(nodes) != 1:
        raise AssertionError(f'{SCRIPT} assigns {name} {len(nodes)} times')
    lines = text.splitlines(keepends=True)
    return ''.join(lines[:nodes[0].lineno - 1]) + f'{name} = {value}\n' + ''.join(lines[nodes[0].end_lineno:])


def selector_text(*failures, always_required=False):
    text = assigned(SCRIPT.read_text(), 'KNOWN_FAILURES', '{\n' + ''.join(f'    {label!r},\n' for label in failures) + '}')
    text = assigned(text, 'DEMOTION_EXCEPTIONS', 'set()')
    return text if always_required else assigned(text, 'ALWAYS_REQUIRED', 'set()')


class RequiredFixture(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        self.env = dict(os.environ, GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull,
                        BAZEL=str(self.root / 'bazel'))
        for name in ('GITHUB_WORKSPACE', 'GITHUB_ACTIONS', 'LEGION_TARGET_BAZEL', 'LEGION_VET_STATUS_FD',
                     'LEGION_BUILD_SERVICE', 'ACTIONS_ID_TOKEN_REQUEST_URL'):
            self.env.pop(name, None)
        self.git('init', '-q')
        self.git('config', 'user.email', 'test@example.com')
        self.git('config', 'user.name', 'test')
        self.write('bazel', r'''#!/bin/sh
set -eu
printf "%s\n" "$@" > query
emit() {
    rows=$(cat "$1")
    if [ -n "$rows" ]; then printf '%s\n' "$rows"; fi
}
case "$*" in
    *'attr(size,'*)
        emit results
        case "$*" in
            *'//bazel/go:check_go_'*)
                pattern=${*#*'attr(size, "'}
                pattern=${pattern%%'"'*}
                if [ -n "${WORKSPACE_GUARD_SIZE:-}" ] && printf '%s\n' "$WORKSPACE_GUARD_SIZE" | grep -Eq "$pattern"; then
                    for guard in check_go_mod_tidy check_go_modules_listed check_go_work_sum; do
                        case "$*" in *"//bazel/go:$guard"*) printf '{"type":"RULE","rule":{"name":"//bazel/go:%s","ruleClass":"sh_test"}}\n' "$guard" ;; esac
                    done
                fi
                ;;
        esac
        case "$*" in
            *'//:gazelle_test)'*|*'//:gazelle_test '*)
                if [ -f missing-gazelle ]; then
                    echo "no such target '//:gazelle_test'" >&2
                    exit 1
                fi
                case "$*" in
                    *'attr(size, "^small$"'*)
                        if [ -f gazelle ]; then emit gazelle; fi
                        ;;
                esac
                ;;
        esac
        case "$*" in
            *'//scripts:*'*)
                if [ -f script_tests ]; then emit script_tests; fi
                ;;
        esac
        case "$*" in
            *'//packages/envoy/cmd/dispatch:*'*)
                if [ -f openapi ]; then emit openapi; fi
                ;;
        esac
        case "$*" in
            *'//packages/envoy/internal/dispatch/architecture/notes:notes_front_matter_test'*)
                if [ -f notes ]; then emit notes; fi
                ;;
        esac
        ;;
    *'kind(".* rule$", $pool)'*) cat present ;;
    *) exit 2 ;;
esac
exit "${STATUS:-0}"
''')
        (self.root / 'bazel').chmod(0o755)
        self.write('.github/scripts/ci-required.py', selector_text('//scripts:known_failure'))
        self.write('.github/changelog-packages', 'packages/envoy\nplugins/one\n')
        for path in ('BUILD.bazel', 'scripts/BUILD', 'pkg/BUILD.bazel', 'pkg/nested/BUILD',
                     'packages/daemon/sub/BUILD.bazel', 'packages/envoy/sub/BUILD.bazel',
                     'packages/envoy/infra/sub/BUILD.bazel', 'pkg/old', 'pkg/nested/removed'):
            self.write(path)
        self.results('sh_test rule //:gazelle_test', path='gazelle')
        notes = '//packages/envoy/internal/dispatch/architecture/notes:notes_front_matter_test'
        self.results(f'sh_test rule {notes}', path='notes')
        self.base = self.commit()

    def write(self, path, data=''):
        file = self.root / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(data)

    def git(self, *args):
        return subprocess.check_output(['git', *args], env=self.env, cwd=self.root, text=True).strip()

    def commit(self):
        self.git('add', '-A')
        self.git('commit', '-qm', 'fixture')
        return self.git('rev-parse', 'HEAD')

    def comparison(self, rows, tags=None):
        workspace = self.root / 'base'
        self.git('worktree', 'add', '-q', '--detach', str(workspace), self.base)
        self.env['GITHUB_WORKSPACE'] = str(workspace)
        self.env['LEGION_TARGET_BAZEL'] = str(workspace / 'bazel')
        self.results(rows, tags, path=workspace / 'results')
        return workspace

    def results(self, rows, tags=None, *, path='results'):
        entries = []
        for line in rows.splitlines():
            kind, _, label = line.rpartition(' ')
            if kind == 'source file':
                entry = {'type': 'SOURCE_FILE', 'sourceFile': {'name': label}}
            else:
                attrs = [{'name': 'tags', 'stringListValue': (tags or {}).get(label, [])}]
                entry = {'type': 'RULE', 'rule': {'name': label, 'ruleClass': kind.removesuffix(' rule'), 'attribute': attrs}}
            entries.append(json.dumps(entry))
        self.write(path, '\n'.join(entries))

    def select(self, head, rows='', *, fails=False, tags=None, mode=(), pass_fds=()):
        self.results(rows, tags)
        script = Path(self.env.get('GITHUB_WORKSPACE', SCRIPT.parents[2])) / '.github/scripts/ci-required.py'
        result = subprocess.run([sys.executable, '-I', script, self.base, head, *mode], env=self.env,
                                cwd=self.root, capture_output=True, text=True, pass_fds=pass_fds)
        if fails:
            self.assertNotEqual(0, result.returncode, result)
            self.assertEqual('', result.stdout)
        else:
            self.assertEqual(0, result.returncode, result.stderr)
        return result


class RequiredTest(RequiredFixture):
    def test_a_live_test_or_its_selection_selects_the_proof_selection_check(self):
        inputs = runpy.run_path(str(SCRIPT))['changed_inputs']
        cases = (
            ('packages/daemon/internal/daemon/child_adoption_live_test.go', True),
            ('packages/daemon/internal/daemon/test_parts.bzl', True),
            ('packages/daemon/internal/daemon/BUILD.bazel', True),
            ('packages/daemon/internal/runtime/tmux/shared_review_live_test.go', True),
            ('packages/envoy/cmd/dispatch/issue-create.sh', True),
            ('scripts/e2e/lib/proofs.bzl', True),
            ('scripts/e2e/lib/unrelated.sh', False),
            ('packages/daemon/internal/daemon/daemon.go', False),
        )
        for path, _ in cases:
            self.write(str(Path(path).parent / 'BUILD.bazel'))
            self.write(path)
        base = self.commit()
        with contextlib.chdir(self.root):
            for path, selects in cases:
                with self.subTest(path=path):
                    self.write(path, 'changed')
                    head = self.commit()
                    self.assertEqual(selects, 'proof_selection_test' in inputs(base, head)[-1])
                    base = head

    def test_broker_check_follows_the_dispatch_client_and_its_live_fixture(self):
        broker = '//scripts:dispatch_broker_role_test'
        self.results(f'source file //scripts:BUILD\nsh_test rule {broker}\nsh_test rule //scripts:other',
                     path='script_tests')
        client = 'packages/daemon/internal/dispatch'
        daemon = 'packages/daemon/internal/daemon'
        for directory in (client, daemon):
            self.write(directory + '/BUILD.bazel')
        self.write(client + '/client.go')
        self.base = self.commit()
        self.write(client + '/client.go', 'changed')
        changed = self.commit()
        (self.root / client / 'client.go').unlink()
        deleted = self.commit()
        self.write(client + '/client.go')
        self.write(client + '/new.go')
        added = self.commit()
        self.write(daemon + '/dispatch_broker_live_test.go')
        both = self.commit()
        (self.root / client / 'new.go').unlink()
        fixture = self.commit()
        self.git('checkout', '-q', '--detach', self.base)
        self.write(client + '-old/client.go')
        self.write(daemon + '/other_test.go')
        unrelated = self.commit()
        document = f'//{client}:api_document_test'
        builds = ''.join(f'source file //{package}:BUILD.bazel\n' for package in (client, daemon))
        dispatch_rows = f'source file //{client}:BUILD.bazel\nsh_test rule {document}\n'
        daemon_rows = builds + f'sh_test rule {document}\n'
        each = [document, '//packages/daemon:go_vet_darwin', '//packages/daemon:go_vet_e2e']
        workspace = self.comparison('')
        for head, rows, tests in (
            (changed, dispatch_rows, [broker]),
            (deleted, dispatch_rows, [broker]),
            (added, dispatch_rows, [broker]),
            (fixture, daemon_rows, [broker]),
            (both, daemon_rows, [broker]),
            (unrelated, daemon_rows + 'source file //:BUILD.bazel\n', []),
        ):
            with self.subTest(head=head):
                self.git('checkout', '-q', '--detach', head)
                self.results(rows, path=workspace / 'results')
                self.assertEqual(['//:gazelle_test', *each, *tests], self.select(head, rows).stdout.splitlines())
        self.git('checkout', '-q', '--detach', both)
        self.assertEqual('', self.select(both, builds, mode=('larger',)).stdout)

    def test_an_architecture_notes_label_that_names_no_test_fails_selection(self):
        note = '.dispatch/architecture/dispatch-events.md'
        label = '//packages/envoy/internal/dispatch/architecture/notes:notes_front_matter_test'
        root = 'source file //:BUILD.bazel\n'
        self.write(note)
        self.base = self.commit()
        self.write(note, 'changed')
        (self.root / 'notes').unlink()
        head = self.commit()
        self.comparison(root)
        result = self.select(head, root, fails=True)
        self.assertIn(f'Removed or renamed required test: {label}\n', result.stderr)
        self.assertIn(f'Required test is not a small nonmanual test rule: {label}', result.stderr)

    def test_shared_model_config_selects_only_the_fence_model_and_rejects_its_demotion(self):
        fence = 'packages/envoy/internal/dispatch/legion/fencemodel'
        packages = ['tests/models', fence]
        for package in packages:
            self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write('tests/models/manifest.json')
        head = self.commit()
        target = f'//{fence}:formal_model_dispatch_fence'
        rows = ''.join(f'source file //{package}:BUILD.bazel\n' for package in packages)
        rows += ''.join(f'sh_test rule {label}\n' for label in (target, f'//{fence}:other_test'))
        self.comparison(rows)
        self.assertEqual([target], self.select(head, rows).stdout.splitlines())
        self.results(f'source file //{fence}:BUILD.bazel\nsh_test rule {target}\n', path='present')
        result = self.select(head, rows, tags={target: ['manual']}, fails=True)
        self.assertIn('no longer small and nonmanual: ' + target, result.stderr)

    def test_a_change_of_the_server_selects_the_dead_code_and_import_checks(self):
        server = 'packages/envoy/cmd/dispatch'
        dead_code = 'packages/envoy/checks/dead-code'
        order = 'packages/envoy/checks/subject-order'
        for package in (server, dead_code, order):
            self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write(server + '/main.go')
        head = self.commit()
        tests = [f'//{dead_code}:deadcode_test', f'//{dead_code}:unused_test', f'//{order}:subject_order_test']
        added = f'//{order}:a_run_that_the_base_lacks_test'
        rows = ''.join(f'source file //{package}:BUILD.bazel\n' for package in (server, dead_code, order))
        rows += ''.join(f'sh_test rule {label}\n' for label in tests)
        self.comparison(rows)
        result = self.select(head, rows + f'sh_test rule {added}\n')
        self.assertEqual(sorted(tests + [added, '//:gazelle_test', '//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux']),
                         result.stdout.splitlines())

    def test_the_dead_code_and_import_checks_follow_the_changed_envoy_package(self):
        selector = runpy.run_path(str(SCRIPT))
        definitions = {'packages/envoy/checks/dead-code': '100644'}
        module = {'//packages/envoy/checks/dead-code:deadcode_test'}
        server = module | {'//packages/envoy/checks/dead-code:unused_test'}
        for changed, expected in (
            ('packages/envoy', module), ('packages/envoy/internal/bus', module), ('packages/envoy/cmd/dispatch-seed', module),
            ('packages/envoy/cmd/dispatch', server), ('packages/envoy/cmd/dispatch/routes', server),
            ('packages/envoy/internal/dispatch', server), ('packages/envoy/internal/dispatch/api', server),
            ('packages/envoy/infra', set()), ('packages/envoy/infra/gcp', set()), ('packages/envoy-client', set()),
        ):
            with self.subTest(changed=changed):
                self.assertEqual(expected, selector['related_targets']({changed}, definitions, set()))
                self.assertEqual(bool(expected), selector['changes_envoy_module']({changed}))

    def test_a_change_of_dispatchs_document_or_of_the_daemon_selects_the_document_test(self):
        related = runpy.run_path(str(SCRIPT))['related_targets']
        client = 'packages/daemon/internal/dispatch'
        check = {f'//{client}:api_document_test'}
        for package in ('packages/contracts', 'packages/envoy/internal/contracts', 'packages/envoy/steprecord',
                        'packages/envoy/dispatchwire/report', 'packages/daemon', 'packages/daemon/internal/daemon', client):
            with self.subTest(package=package):
                self.assertLessEqual(check, related({package}, {client: '100644'}, set()))
                self.assertEqual(set(), related({package}, {}, set()))
        for package in ('packages/contracts-old', 'packages/daemonx', 'packages/envoy/dispatchbody', 'packages', ''):
            with self.subTest(package=package):
                self.assertEqual(set(), related({package}, {client: '100644'}, set()))

    def test_envoy_contracts_and_harness_changes_select_the_openapi_checks(self):
        related = runpy.run_path(str(SCRIPT))['related_targets']
        server = 'packages/envoy/cmd/dispatch'
        checks = {f'//{server}:openapi_check', f'//{server}:openapi_hooks_check'}
        for package in ('packages/envoy', 'packages/envoy/internal/dispatch/api', server, 'packages/envoy/internal/bus',
                        'packages/envoy/internal/dispatch/api/tests/routes', 'packages/contracts',
                        'packages/contracts/schemas', 'bazel/sh', 'bazel/sh/sub'):
            with self.subTest(package=package):
                self.assertEqual(checks, related({package}, {server: '100644'}, set()))
                self.assertEqual(set(), related({package}, {}, set()))
        for package in ('packages/daemon', 'packages/daemon/internal/daemon', 'packages/envoy/infra',
                        'packages/envoy/infra/gcp', 'packages/envoy-client', 'packages/contracts-other',
                        'packages/dispatch', 'docs/site', '', 'bazel/go', 'bazel/control', 'bazel/shell'):
            with self.subTest(package=package):
                self.assertEqual(set(), related({package}, {server: '100644'}, set()))

    def test_route_and_openapi_entry_changes_select_the_checks_but_daemon_and_infra_changes_do_not(self):
        server, api = 'packages/envoy/cmd/dispatch', 'packages/envoy/internal/dispatch/api'
        infra = 'packages/envoy/infra/sub'
        contracts, daemon = 'packages/contracts', 'packages/daemon/internal/daemon'
        checks = [f'//{server}:openapi_check', f'//{server}:openapi_hooks_check']
        cases = (
            (api + '/routes_release.go', api, True,
             ['//:gazelle_test', '//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux']),
            (contracts + '/schemas/dispatch-openapi-v2/paths/release%2Fhandback.json', contracts, True, []),
            (daemon + '/daemon.go', daemon, False,
             ['//:gazelle_test', '//packages/daemon:go_vet_darwin', '//packages/daemon:go_vet_e2e']),
            (infra + '/infra.go', infra, False,
             ['//:gazelle_test', '//packages/envoy/infra:go_vet_darwin', '//packages/envoy/infra:go_vet_live']),
        )
        for package in (server, api, contracts, daemon):
            self.write(package + '/BUILD.bazel')
        for path, *_ in cases:
            self.write(path)
        self.base = self.commit()
        heads = []
        for path, *_ in cases:
            self.git('checkout', '-q', '--detach', self.base)
            self.write(path, 'changed\n')
            heads.append(self.commit())
        workspace = self.comparison('')
        server_build = f'source file //{server}:BUILD.bazel\n'
        self.results(OPENAPI_ROWS, path='openapi')
        for (path, package, selected, others), head in zip(cases, heads):
            with self.subTest(path=path):
                self.git('checkout', '-q', '--detach', head)
                rows = f'source file //{package}:BUILD.bazel\ngo_test rule //{package}:unit\n'
                self.results(rows, path=workspace / 'results')
                self.results(server_build if package == api else OPENAPI_ROWS, path=workspace / 'openapi')
                result = self.select(head, rows)
                expected = [f'//{package}:unit', *others, *(checks if selected else [])]
                self.assertEqual(sorted(expected), result.stdout.splitlines())
                self.assertEqual(selected, f'//{server}:*' in (self.root / 'query').read_text())

    def test_a_go_mod_or_go_work_change_selects_the_openapi_checks_but_a_sum_change_does_not(self):
        server, daemon = 'packages/envoy/cmd/dispatch', 'packages/daemon'
        checks = [f'//{server}:openapi_check', f'//{server}:openapi_hooks_check']
        vets = ['//:gazelle_test', f'//{daemon}:go_vet_darwin', f'//{daemon}:go_vet_e2e']
        module_rows = f'source file //{daemon}:BUILD.bazel\ngo_test rule //{daemon}:unit\n'
        root_rows = f'source file //:BUILD.bazel\nsource file //{daemon}:BUILD.bazel\n'
        cases = (
            (daemon + '/go.mod', module_rows, True, [f'//{daemon}:unit', *vets]),
            ('go.work', root_rows, True, ['//:gazelle_test']),
            (daemon + '/go.sum', module_rows, False, [f'//{daemon}:unit', *vets]),
            ('go.work.sum', root_rows, False, []),
        )
        for package in (server, daemon):
            self.write(package + '/BUILD.bazel')
        for path, *_ in cases:
            self.write(path)
        self.base = self.commit()
        heads = []
        for path, *_ in cases:
            self.git('checkout', '-q', '--detach', self.base)
            self.write(path, 'replace example.com/renderer => example.com/fork v1.0.0\n')
            heads.append(self.commit())
        workspace = self.comparison('')
        self.results(OPENAPI_ROWS, path='openapi')
        self.results(OPENAPI_ROWS, path=workspace / 'openapi')
        for (path, rows, selected, others), head in zip(cases, heads):
            with self.subTest(path=path):
                self.git('checkout', '-q', '--detach', head)
                self.results(rows, path=workspace / 'results')
                result = self.select(head, rows)
                self.assertEqual(sorted([*others, *(checks if selected else [])]), result.stdout.splitlines())
                self.assertEqual(selected, f'//{server}:*' in (self.root / 'query').read_text())

    def test_a_change_cannot_drop_an_openapi_check_that_the_selector_names(self):
        server = 'packages/envoy/cmd/dispatch'
        checks = [f'//{server}:openapi_check', f'//{server}:openapi_hooks_check']
        self.write(server + '/BUILD.bazel')
        self.base = self.commit()
        self.write(server + '/BUILD.bazel', 'renamed')
        renamed = self.commit()
        build, proof_selection_package_row = f'source file //{server}:BUILD.bazel\n', 'source file //scripts:BUILD\n'
        self.comparison(build + proof_selection_package_row + ''.join(f'sh_test rule {label}\n' for label in checks))
        for removed in checks:
            with self.subTest(removed=removed):
                survivors = build + f'sh_test rule //{server}:openapi_renamed_check\n'
                survivors += ''.join(f'sh_test rule {label}\n' for label in checks if label != removed)
                self.results(survivors, path='present')
                rejected = self.select(renamed, survivors + proof_selection_package_row, fails=True)
                self.assertIn(f'Removed or renamed a required test that the selector names: {removed}\n', rejected.stderr)
                self.assertNotIn(f'Removed or renamed required test: {removed}', rejected.stderr)
                self.assertIn('RELATED_TESTS', rejected.stderr)

    def test_removing_an_openapi_input_package_still_selects_both_checks(self):
        server, api = 'packages/envoy/cmd/dispatch', 'packages/envoy/internal/dispatch/api'
        contracts = 'packages/contracts'
        checks = [f'//{server}:openapi_check', f'//{server}:openapi_hooks_check']
        for package in (server, api, contracts):
            self.write(package + '/BUILD.bazel')
        self.write(contracts + '/schemas/dispatch-openapi-v2/paths/entry.json')
        self.base = self.commit()
        cases = ((api, 'moved-api'), (contracts, None))
        heads = []
        for removed, moved in cases:
            self.git('checkout', '-q', '--detach', self.base)
            directory = self.root / removed
            if moved:
                directory.rename(self.root / moved)
            else:
                (directory / 'BUILD.bazel').unlink()
            heads.append(self.commit())
        workspace = self.comparison('')
        self.results(OPENAPI_ROWS, path=workspace / 'openapi')
        self.results(OPENAPI_ROWS, path='openapi')
        for (removed, moved), head in zip(cases, heads):
            with self.subTest(removed=removed, moved=moved):
                self.git('checkout', '-q', '--detach', head)
                root = 'source file //:BUILD.bazel\n'
                expected = ['//:gazelle_test', *checks]
                if moved:
                    head_rows = root + f'source file //{moved}:BUILD.bazel\n'
                    expected.extend(['//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux'])
                else:
                    root += 'source file //scripts:BUILD\nsh_test rule //scripts:broker_role_inputs_test\n'
                    head_rows = root
                    expected.append('//scripts:broker_role_inputs_test')
                self.results(root + f'source file //{removed}:BUILD.bazel\n', path=workspace / 'results')
                self.assertEqual(sorted(expected), self.select(head, head_rows).stdout.splitlines())

    def test_deleting_the_dispatch_build_honors_only_exact_exceptions_on_the_base(self):
        server = 'packages/envoy/cmd/dispatch'
        public, hooks = f'//{server}:openapi_check', f'//{server}:openapi_hooks_check'
        script = '.github/scripts/ci-required.py'
        selector = (self.root / script).read_text()
        self.write(server + '/BUILD.bazel')
        unapproved = self.commit()
        self.write(script, selector.replace('DEMOTION_EXCEPTIONS = ', f'DEMOTION_EXCEPTIONS = {{{public!r}}} | ', 1))
        approved = self.commit()
        remaining = 'source file //:BUILD.bazel\nsource file //scripts:BUILD\n'
        base_rows = remaining + f'source file //{server}:BUILD.bazel\nsh_test rule {public}\nsh_test rule {hooks}\n'
        for base in (unapproved, approved):
            with self.subTest(approved_on_base=(base == approved)):
                self.git('checkout', '-q', '--detach', base)
                self.base = base
                (self.root / server / 'BUILD.bazel').unlink()
                self.write(script, selector.replace('DEMOTION_EXCEPTIONS = ',
                                                    f'DEMOTION_EXCEPTIONS = {{{public!r}, {hooks!r}}} | ', 1))
                head = self.commit()
                workspace = self.comparison(base_rows)
                try:
                    result = self.select(head, remaining, fails=True)
                finally:
                    self.git('worktree', 'remove', '--force', str(workspace))
                refusal = 'Removed or renamed a required test that the selector names: '
                self.assertIn(f'{refusal}{hooks}\n', result.stderr)
                if base == approved:
                    self.assertIn(f'Approved change to required test: {public}\n', result.stderr)
                    self.assertNotIn(f'{refusal}{public}\n', result.stderr)
                else:
                    self.assertIn(f'{refusal}{public}\n', result.stderr)


class SelectionGuardTest(RequiredFixture):
    def test_known_failures_cannot_hide_a_deleted_migration_check(self):
        squawk = '//packages/envoy:squawk_migrations'
        self.write('.github/scripts/ci-required.py', selector_text(squawk, always_required=True))
        self.assert_a_listed_check_cannot_go('packages/envoy', squawk, '//packages/envoy:edited_migrations')

    def assert_a_listed_check_cannot_go(self, package, check, other):
        self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write(package + '/BUILD.bazel', 'changed')
        head = self.commit()
        build = f'source file //{package}:BUILD.bazel\n'
        rows = build + f'sh_test rule {other}\nsh_test rule {check}\n'
        self.comparison(rows)
        self.results(rows, path='present')
        kept = self.select(head, rows)
        self.assertIn(f'{other}\n', kept.stdout)
        self.assertNotIn(check, kept.stdout)
        self.assertIn(f'Omitted from required check (fails on main): {check}\n', kept.stderr)
        survivors = build + f'sh_test rule {other}\n'
        for present in (survivors, survivors + f'filegroup rule {check}\n'):
            with self.subTest(present=present):
                self.results(present, path='present')
                rejected = self.select(head, survivors, fails=True)
                self.assertIn(f'No test rule in the merge for a check that every pull request runs: {check}\n',
                              rejected.stderr)
