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
MATRIX = SCRIPT.parents[2] / 'bazel/go/vet_tag_matrix.py'


def assigned(text, name, value):
    nodes = [node for node in ast.parse(text).body if isinstance(node, ast.Assign) and
             [getattr(target, 'id', None) for target in node.targets] == [name]]
    if len(nodes) != 1:
        raise AssertionError(f'{SCRIPT} assigns {name} {len(nodes)} times')
    lines = text.splitlines(keepends=True)
    return ''.join(lines[:nodes[0].lineno - 1]) + f'{name} = {value}\n' + ''.join(lines[nodes[0].end_lineno:])


def selector_text(*failures, always_required=False, demotion_exceptions=()):
    text = assigned(SCRIPT.read_text(), 'KNOWN_FAILURES', '{\n' + ''.join(f'    {label!r},\n' for label in failures) + '}')
    text = assigned(text, 'DEMOTION_EXCEPTIONS', repr(set(demotion_exceptions)))
    text = assigned(text, 'GAZELLE_TEST', repr('//:gazelle_test'))
    text = assigned(text, 'NOTE_CHECK', repr('//packages/envoy/internal/dispatch/architecture/notes:notes_front_matter_test'))
    return text if always_required else assigned(text, 'ALWAYS_REQUIRED', 'set()')


class RequiredFixture(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        self.env = dict(os.environ, GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull,
                        BAZEL=str(self.root / 'fake-bazel'))
        for name in ('GITHUB_WORKSPACE', 'GITHUB_ACTIONS', 'LEGION_TARGET_BAZEL', 'LEGION_VET_STATUS_FD',
                     'LEGION_BUILD_SERVICE', 'ACTIONS_ID_TOKEN_REQUEST_URL'):
            self.env.pop(name, None)
        self.git('init', '-q')
        self.git('config', 'user.email', 'test@example.com')
        self.git('config', 'user.name', 'test')
        self.write('fake-bazel', r'''#!/bin/sh
set -eu
printf "%s\n" "$@" > query
emit() {
    rows=$(cat "$1")
    if [ -n "$rows" ]; then printf '%s\n' "$rows"; fi
}
case "$*" in
    *'buildfiles($inputs)'*) emit graph ;;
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
            *'//packages/envoy/internal/dispatch/architecture/notes:notes_front_matter_test'*)
                if [ -f notes ]; then emit notes; fi
                ;;
        esac
        ;;
    *'kind(".* rule$", $pool)'*) cat present ;;
    'info output_base') printf '%s\n' "$PWD/output_base" ;;
    *) exit 2 ;;
esac
exit "${STATUS:-0}"
''')
        (self.root / 'fake-bazel').chmod(0o755)
        self.write_selector()
        self.write('.github/changelog-packages', 'packages/envoy\nplugins/one\n')
        for path in ('BUILD.bazel', 'scripts/BUILD', 'pkg/BUILD.bazel', 'pkg/nested/BUILD',
                     'packages/daemon/sub/BUILD.bazel', 'packages/envoy/sub/BUILD.bazel',
                     'packages/envoy/infra/sub/BUILD.bazel', 'pkg/old', 'pkg/nested/removed'):
            self.write(path)
        self.results('sh_test rule //:gazelle_test', path='gazelle')
        notes = '//packages/envoy/internal/dispatch/architecture/notes:notes_front_matter_test'
        self.results(f'sh_test rule {notes}', path='notes')
        self.base = self.commit()

    def write_selector(self, *, known_failures=('//scripts:known_failure',), demotion_exceptions=()):
        self.write('.github/scripts/ci-required.py',
                   selector_text(*known_failures, demotion_exceptions=demotion_exceptions))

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
        self.env['LEGION_TARGET_BAZEL'] = str(workspace / 'fake-bazel')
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
        self.assertNotIn('Removed or renamed required test:', result.stderr)
        self.assertIn(f'Required test is not a small nonmanual test rule: {label}', result.stderr)

    def test_changing_a_note_requires_a_small_notes_test_even_when_the_base_has_no_small_test(self):
        note = '.dispatch/architecture/dispatch-events.md'
        package = 'packages/envoy/internal/dispatch/architecture/notes'
        label = f'//{package}:notes_front_matter_test'
        self.write(f'{package}/BUILD.bazel', 'test_suite(name = "notes_front_matter_test")\n')
        (self.root / 'notes').unlink()
        self.write(note)
        self.base = self.commit()
        self.write(note, 'changed')
        head = self.commit()
        rows = 'source file //:BUILD.bazel\nsh_test rule //:other_test\n'
        self.comparison(rows)
        result = self.select(head, rows, fails=True)
        self.assertIn(f'Required test is not a small nonmanual test rule: {label}', result.stderr)
        self.assertIn('first merge a selector that names the new test', result.stderr)

    def test_renaming_the_notes_test_is_refused_even_when_no_note_changed(self):
        package = 'packages/envoy/internal/dispatch/architecture/notes'
        build = f'source file //{package}:BUILD.bazel\n'
        old = f'//{package}:notes_front_matter_test'
        new = f'//{package}:renamed_notes_test'
        self.write(f'{package}/BUILD.bazel', '# declares the original test\n')
        self.base = self.commit()
        self.write(f'{package}/BUILD.bazel', '# declares the new test only\n')
        head = self.commit()
        self.comparison(build + f'sh_test rule {old}\n')
        rows = build + f'sh_test rule {new}\n'
        self.results(rows, path='present')
        result = self.select(head, rows, fails=True)
        self.assertIn(f'Required test is not a small nonmanual test rule: {old}', result.stderr)
        self.assertIn('first merge a selector that names the new test', result.stderr)
        self.assertNotIn('DEMOTION_EXCEPTIONS', result.stderr)

    def test_a_known_failure_cannot_hide_the_removal_of_the_notes_test(self):
        package = 'packages/envoy/internal/dispatch/architecture/notes'
        label = f'//{package}:notes_front_matter_test'
        self.write_selector(known_failures=(label,))
        self.write(f'{package}/BUILD.bazel', '# declares the original test\n')
        self.base = self.commit()
        self.write(f'{package}/BUILD.bazel', '# declares the replacement only\n')
        head = self.commit()
        build = f'source file //{package}:BUILD.bazel\n'
        self.comparison(build + f'sh_test rule {label}\n')
        rows = build + f'sh_test rule //{package}:replacement_test\n'
        self.results(rows, path='present')
        result = self.select(head, rows, fails=True)
        self.assertIn(f'Required test is not a small nonmanual test rule: {label}', result.stderr)
        self.assertIn('first merge a selector that names the new test', result.stderr)

    def test_a_directory_with_a_go_suffix_does_not_select_gazelle(self):
        self.write('pkg/x.go/fixture')
        self.base = self.commit()
        build = 'source file //pkg:BUILD.bazel\n'
        self.write('pkg/added')
        without_go = self.commit()
        self.write('pkg/real.go', 'package pkg\n')
        with_go = self.commit()
        self.git('checkout', '-q', '--detach', without_go)
        self.comparison(build)
        self.assertEqual('', self.select(without_go, build).stdout)
        self.git('checkout', '-q', '--detach', with_go)
        self.assertEqual('//:gazelle_test\n', self.select(with_go, build).stdout)

    def test_replacing_a_go_file_with_a_submodule_selects_gazelle(self):
        changed = runpy.run_path(str(SCRIPT))['gazelle_changed']
        path = 'pkg/x.go'
        self.write(path, 'package pkg\n')
        with_go = self.commit()
        (self.root / path).unlink()
        self.git('update-index', '--cacheinfo', f'160000,{self.base},{path}')
        self.git('commit', '-qm', 'replace Go file with submodule')
        with_gitlink = self.git('rev-parse', 'HEAD')
        self.assertEqual(f'T\t{path}', self.git('diff', '--name-status', with_go, with_gitlink))
        with contextlib.chdir(self.root):
            self.assertFalse(changed(self.base, with_gitlink))
            self.assertTrue(changed(with_go, with_gitlink))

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

    def test_head_queries_give_build_and_tests_heap_at_the_build_service(self):
        # Where Build and test signs in to the build service, it gives the tested checkout's Bazel server an 8 GiB heap.
        # A query there with other startup options starts a server that Bazel restarts for the tests.
        self.write('pkg/a.txt', 'changed')
        head = self.commit()
        rows = 'source file //pkg:BUILD.bazel\nsh_test rule //pkg:a_test\n'
        workspace = self.comparison(rows)
        url, token = 'https://token.invalid', 'token'
        for tested, plan, oidc_url, oidc_token, startup in (
                ('true', 'true', url, token, ['--host_jvm_args=-Xmx8g']),
                ('true', 'false', url, token, ['--host_jvm_args=-Xmx8g']),
                ('true', 'true', '', token, []), ('true', 'true', url, '', []),
                ('false', 'true', url, token, [])):
            with self.subTest(tested=tested, plan=plan, url=oidc_url, token=oidc_token):
                self.env.update(LEGION_TESTED_BUILD_SERVICE=tested, LEGION_BUILD_SERVICE=plan,
                                ACTIONS_ID_TOKEN_REQUEST_URL=oidc_url, ACTIONS_ID_TOKEN_REQUEST_TOKEN=oidc_token)
                self.select(head, rows)
                self.assertEqual(startup + ['query'], (self.root / 'query').read_text().splitlines()[:len(startup) + 1])
                self.assertEqual('query', (workspace / 'query').read_text().splitlines()[0])

    def test_a_change_of_the_agent_session_step_selects_its_lean_comparison_and_rejects_its_demotion(self):
        step = 'packages/daemon/internal/core/agentsession'
        lean = step + '/lean'
        for package in (step, lean):
            self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write(step + '/step.go')
        head = self.commit()
        compared = [f'//{lean}:step_agentsession_fixed_seed_test', f'//{lean}:step_agentsession_test']
        rows = ''.join(f'source file //{package}:BUILD.bazel\n' for package in (step, lean))
        rows += ''.join(f'sh_test rule {label}\n' for label in (*compared, f'//{lean}:entry_test_test'))
        self.comparison(rows)
        self.assertEqual(sorted(['//:gazelle_test', '//packages/daemon:go_vet_darwin', '//packages/daemon:go_vet_e2e', *compared]),
                         self.select(head, rows).stdout.splitlines())
        self.results(''.join(row + '\n' for row in rows.splitlines() if f'//{lean}:' in row), path='present')
        for label in compared:
            with self.subTest(label=label):
                result = self.select(head, rows, tags={label: ['manual']}, fails=True)
                self.assertIn('no longer small and nonmanual: ' + label, result.stderr)

    def test_the_lean_comparison_follows_each_package_of_the_agent_session_step(self):
        related = runpy.run_path(str(SCRIPT))['related_targets']
        step = 'packages/daemon/internal/core/agentsession'
        lean = step + '/lean'
        compared = {f'//{lean}:step_agentsession_fixed_seed_test', f'//{lean}:step_agentsession_test'}
        for package, expected in (
            (step, compared), (lean, compared), (lean + '/leancores', compared), (step + '/leancopy', compared),
            (step + '/leancopy/leancodec', compared), (step + '/leancopy/leanlink', compared),
            (step + '-old', set()), ('packages/daemon/internal/core', set()),
            ('packages/daemon/internal/agentsession/driver', set()),
        ):
            with self.subTest(package=package):
                self.assertEqual(expected, related({package}, {lean: '100644'}, set()))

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

    def test_a_route_that_an_api_document_gains_or_loses_selects_the_tests_that_hold_the_documents(self):
        contracts = 'packages/contracts'
        readers = {
            'packages/envoy/cmd/dispatch': ['openapi_check', 'openapi_hooks_check'],
            'packages/envoy/cmd/merge-bot-check': ['merge-bot-check_test'],
            'packages/pi-legion': ['bun_test_controller_p0_api_fields'],
            'scripts/search-measure': ['unittest_measure_test'],
        }
        routes = contracts + '/schemas/dispatch-openapi-v2/paths/%2Fapi%2Fv2%2F'
        for package in (contracts, *readers):
            self.write(package + '/BUILD.bazel')
        self.write(routes + 'old.json')
        self.base = self.commit()
        self.write(routes + 'new.json')
        gained = self.commit()
        self.git('checkout', '-q', '--detach', self.base)
        (self.root / (routes + 'old.json')).unlink()
        lost = self.commit()
        tests = [f'//{package}:{name}' for package, names in readers.items() for name in names]
        rows = ''.join(f'source file //{package}:BUILD.bazel\n' for package in (contracts, *readers))
        rows += ''.join(f'sh_test rule {label}\n' for label in (*tests, '//packages/pi-legion:other_test'))
        self.comparison(rows)
        for change, head in (('gained', gained), ('lost', lost)):
            with self.subTest(change=change):
                self.git('checkout', '-q', '--detach', head)
                self.assertEqual(tests, self.select(head, rows).stdout.splitlines())

    def test_a_change_of_an_api_handler_alone_selects_no_test_that_holds_the_documents(self):
        handlers = 'packages/envoy/internal/dispatch/api/checks'
        for package in (handlers, 'packages/envoy/cmd/dispatch', 'packages/envoy/cmd/merge-bot-check',
                        'packages/pi-legion', 'scripts/search-measure'):
            self.write(package + '/BUILD.bazel')
        self.write(handlers + '/route.go')
        self.base = self.commit()
        self.write(handlers + '/route.go', 'changed')
        head = self.commit()
        rows = f'source file //{handlers}:BUILD.bazel\n'
        self.comparison(rows)
        self.assertEqual(['//:gazelle_test', '//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux'],
                         self.select(head, rows).stdout.splitlines())


class DispatchGraphTest(RequiredFixture):
    WEB = 'packages/dispatch'
    BUS = 'packages/envoy/internal/bus'
    LEGIOND = '//packages/daemon/cmd/legiond:legiond_test'
    APP = 'packages/daemon/internal/app/app.go'
    EXTRA = 'packages/daemon/internal/app/extra.go'
    PREVIOUS = tuple(f'e2e_cross_build_previous{suffix}' for suffix in (
        '', '_compatibility', '_safe_delete', '_transport', '_store', '_reload'))
    TESTS = ('bun_test_web_main_list', 'e2e_embedder', 'heavy_bodies_digests_test', 'lint', 'typecheck_app', *PREVIOUS)
    MODULE = ('deb_package(name = "shells", lock = "//bazel/deb:shells.lock.json")\n'
              'fixture(name = "allow", paths = ["packages/test-fixtures/allow.json"])\n')

    def setUp(self):
        super().setUp()
        self.write('.github/scripts/ci-required.py', assigned(
            selector_text('//scripts:known_failure'), 'DISPATCH_TEST_INPUTS',
            "{'packages/contracts': {'heavy_bodies_digests_test'}}"))
        for path in (f'{self.WEB}/BUILD.bazel', f'{self.WEB}/web/BUILD.bazel', f'{self.WEB}/web/main.ts',
                     'packages/contracts/BUILD.bazel', 'packages/contracts/src/a.ts',
                     'packages/contracts/README.md', f'{self.BUS}/BUILD.bazel', f'{self.BUS}/server.sql',
                     'packages/envoy/BUILD.bazel', 'packages/envoy/accesswire/BUILD.bazel',
                     'packages/envoy/accesswire/wire.sql', 'packages/envoy/scripts/BUILD.bazel',
                     'packages/envoy/scripts/dispatch-build-pins.txt', 'bazel/go/BUILD.bazel',
                     'packages/daemon/BUILD.bazel', 'packages/daemon/go.mod', 'packages/daemon/go.sum',
                     'packages/daemon/internal/app/BUILD.bazel', 'packages/daemon/internal/app/app.go',
                     'packages/daemon/cmd/legiond/BUILD.bazel', 'macros/bun/BUILD.bazel', 'macros/bun/defs.bzl',
                     'MODULE.bazel.lock', '.bazelrc', '.bazelversion', 'go.work', 'bazel/deb/shells.lock.json',
                     'packages/test-fixtures/allow.json', 'bazel/runtime.lock.json'):
            self.write(path)
        self.write('MODULE.bazel', self.MODULE)
        self.write(self.APP, 'package app\n')
        self.write(self.EXTRA, 'package app\n')
        self.write('bazel/go/vet_tag_matrix.py', MATRIX.read_text())
        self.write('bazel/runtime.bzl', 'runtime = module_extension(implementation = lambda ctx: ctx.read('
                                        'Label("//bazel:runtime.lock.json")))\n')
        self.base = self.commit()

    def heads(self, *changes, heavy_reads='//packages/contracts:srcs', heavy=True, loads=True, go_work=True,
              markers=True, reads=True):
        """A commit for each change on the base, and the base's checkout and Bazel graph. A change is a list of paths
        to change, or a function that changes the checkout."""
        heads = []
        for change in changes:
            self.git('checkout', '-q', '--detach', self.base)
            if callable(change):
                change()
            for path in () if callable(change) else change:
                self.write(path, 'changed')
            heads.append(self.commit())
        self.workspace = self.comparison('')
        if markers:
            pins = 'FILE:@@//packages/envoy/scripts/dispatch-build-pins.txt 2c26\n' if reads else ''
            external = self.workspace / 'output_base/external'
            external.mkdir(parents=True)
            (external / '@+_repo_rules+dispatch_build_pins.marker').write_text(
                f'5140dc55\n{pins}FILE:@@//packages 0\nDIRENTS:@@//packages 0\nFILE:@@//gone.txt 0\n'
                f'FILE:@@//{self.EXTRA} 0\nFILE:@@rules_go+//go:def.bzl 7d1a\nENV:HOME /root\n')
            # The vet tags read each Go file, and the extra one is read by another repository rule too.
            (external / '@+_repo_rules+legion_vet_tags.marker').write_text(
                f'a1b2\nFILE:@@//go.work 0\nFILE:@@//bazel/go/vet_tag_matrix.py 0\nFILE:@@//{self.APP} 0\n'
                f'FILE:@@//{self.EXTRA} 0\nDIRENTS:@@//packages/daemon 0\n')

        def rule(name, kind, *inputs):
            return {'type': 'RULE', 'rule': {'name': name, 'ruleClass': kind, 'ruleInput': list(inputs)}}

        def source(name):
            return {'type': 'SOURCE_FILE', 'sourceFile': {'name': name}}

        web, bus, app = f'//{self.WEB}', f'//{self.BUS}', '//packages/daemon/internal/app'
        entries = [
            *([rule(f'{web}:heavy_bodies_digests_test', 'sh_test', *([heavy_reads] if heavy_reads else []))]
              if heavy else []),
            rule(f'{web}:typecheck_app', 'sh_test', f'{web}:web_srcs', '@npm//:typescript'),
            rule(f'{web}:bun_test_web_main_list', 'sh_test', f'{web}:web_srcs'),
            rule(f'{web}:web_srcs', 'filegroup', '//packages/contracts:srcs', f'{web}/web:main.ts'),
            rule(f'{web}:e2e_embedder', 'sh_test', f'{bus}:server', '//packages/envoy:dispatch_e2e_binaries'),
            rule(f'{web}:lint', 'sh_test'),
            *(rule(f'{web}:{name}', 'sh_test') for name in self.PREVIOUS),
            {'type': 'GENERATED_FILE', 'generatedFile': {'name': f'{bus}:server', 'generatingRule': f'{bus}:build'}},
            rule(f'{bus}:build', 'genrule', f'{bus}:server.sql'),
            rule('//packages/envoy:dispatch_e2e_binaries', 'filegroup'),
            rule('//packages/contracts:srcs', 'filegroup', '//packages/contracts:src/a.ts'),
            rule(self.LEGIOND, 'go_test', '//:go_work', f'{app}:app'),
            *([rule('//:go_work', 'filegroup', '//packages/daemon:go.mod', '//packages/daemon:go.sum')]
              if go_work else []),
            rule(f'{app}:app', 'go_library', f'{app}:app.go', '@org_golang_x_tools//go/analysis:analysis'),
            source('//packages/contracts:src/a.ts'), source(f'{bus}:server.sql'), source(f'{web}/web:main.ts'),
            source('//packages/daemon:go.mod'), source('//packages/daemon:go.sum'), source(f'{app}:app.go'),
            *([source('//macros/bun:defs.bzl')] if loads else []), source('@rules_go//go:def.bzl'),
        ]
        (self.workspace / 'graph').write_text(''.join(json.dumps(entry) + '\n' for entry in entries))
        return heads

    def selected(self, head, *pool, fails=False):
        """The tests of packages/dispatch, by name, and legiond_test, by label, that the selection of head takes."""
        self.git('checkout', '-q', '--detach', head)
        rows = ''.join(f'source file //{package}:BUILD.bazel\n' for package in pool)
        if self.WEB in pool:
            rows += ''.join(f'sh_test rule //{self.WEB}:{name}\n' for name in self.TESTS)
        if self.LEGIOND[2:].partition(':')[0] in pool:
            rows += f'go_test rule {self.LEGIOND}\n'
        self.results(rows, path=self.workspace / 'results')
        result = self.select(head, rows, fails=fails)
        self.last = result
        if fails:
            return result
        return {line.removeprefix(f'//{self.WEB}:') for line in result.stdout.splitlines()
                if line.startswith(f'//{self.WEB}:') or line == self.LEGIOND}

    def run_graph(self, command, commit=None):
        script = self.workspace / '.github/scripts/ci-required.py'
        return subprocess.run([sys.executable, '-I', script, command, commit or self.base], env=self.env,
                              cwd=self.workspace, capture_output=True, text=True)

    def keep(self):
        return self.run_graph('graph')

    def check(self):
        return self.run_graph('graph-check')

    def test_the_graph_selects_each_dispatch_test_that_reads_a_changed_file(self):
        contracts = 'packages/contracts'
        source, added, readme, wire, server, macro, web = self.heads(
            [f'{contracts}/src/a.ts'], [f'{contracts}/src/b.ts'], [f'{contracts}/README.md'],
            ['packages/envoy/accesswire/wire.sql'], [f'{self.BUS}/server.sql'], ['macros/bun/defs.bzl'],
            [f'{self.WEB}/web/main.ts'])
        readers = {'heavy_bodies_digests_test', 'typecheck_app', 'bun_test_web_main_list'}
        legiond = self.LEGIOND[2:].partition(':')[0]
        for head, pool, expected in (
            (source, (contracts, self.WEB), readers),
            (added, (contracts, self.WEB), readers),
            (readme, (contracts,), set()),
            (wire, ('packages/envoy/accesswire',), set()),
            (server, (self.BUS, self.WEB), {'e2e_embedder'}),
            (macro, ('macros/bun', self.WEB, 'scripts', 'packages/daemon', legiond), {*self.TESTS, self.LEGIOND}),
            # A package below packages/dispatch is not packages/dispatch, whose tests read it through the graph.
            (web, (f'{self.WEB}/web', self.WEB), {'typecheck_app', 'bun_test_web_main_list'}),
        ):
            with self.subTest(pool=pool, expected=expected):
                self.assertEqual(expected, self.selected(head, *pool))

    def test_a_change_that_legiond_test_reads_selects_it(self):
        legiond = self.LEGIOND[2:].partition(':')[0]
        app = 'packages/daemon/internal/app'
        go_mod, go_sum, library, wire = self.heads(
            ['packages/daemon/go.mod'], ['packages/daemon/go.sum'], [f'{app}/app.go'],
            ['packages/envoy/accesswire/wire.sql'])
        for head, pool, expected in (
            (go_mod, ('packages/daemon', legiond), {self.LEGIOND}),
            (go_sum, ('packages/daemon', legiond), {self.LEGIOND}),
            (library, (app, legiond), {self.LEGIOND}),
            (wire, ('packages/envoy/accesswire',), set()),
        ):
            with self.subTest(pool=pool, expected=expected):
                self.assertEqual(expected, self.selected(head, *pool))

    def test_a_changelog_entry_is_no_change_of_its_package(self):
        wire = 'packages/envoy/accesswire/wire.sql'
        entry, added = self.heads([wire, 'packages/envoy/.changes/unreleased/x.yaml'], [wire, 'packages/envoy/new.txt'])
        self.assertEqual(set(), self.selected(entry, 'packages/envoy/accesswire'))
        self.assertIn('//:changelog_fragments_test', self.last.stdout.splitlines())
        self.assertEqual({'e2e_embedder'}, self.selected(added, 'packages/envoy/accesswire', 'packages/envoy', self.WEB))

    def test_an_input_that_the_graph_cannot_show_selects_the_tests_it_reaches(self):
        legiond = self.LEGIOND[2:].partition(':')[0]
        pins, nogo = self.heads(['packages/envoy/scripts/dispatch-build-pins.txt'], ['bazel/go/BUILD.bazel'])
        self.assertEqual(set(self.PREVIOUS), self.selected(pins, 'packages/envoy/scripts', self.WEB))
        self.assertEqual({*self.TESTS, self.LEGIOND}, self.selected(nogo, 'bazel/go', 'scripts', self.WEB, legiond))

    def test_a_graph_that_loses_a_reader_the_table_names_selects_every_test_of_the_graph(self):
        legiond = self.LEGIOND[2:].partition(':')[0]
        head, = self.heads(['packages/contracts/src/a.ts'], heavy_reads=None)
        broken = "['//packages/dispatch:heavy_bodies_digests_test'], which DISPATCH_TEST_INPUTS says read it"
        self.assertEqual({*self.TESTS, self.LEGIOND},
                         self.selected(head, 'packages/contracts', self.WEB, legiond))
        self.assertIn(f"::error::Bazel's graph shows no input in //packages/contracts for {broken}", self.last.stderr)
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        cache = Path(holder.name) / 'graph.json'
        self.env['LEGION_DISPATCH_GRAPH'] = str(cache)
        kept = self.keep()
        self.assertEqual(0, kept.returncode, kept.stderr)
        self.assertEqual(self.base, json.loads(cache.read_text())['base'])
        checked = self.check()
        self.assertNotEqual(0, checked.returncode)
        self.assertIn(broken, checked.stderr)

    def test_a_graph_that_loses_what_legiond_test_reads_selects_it(self):
        legiond = self.LEGIOND[2:].partition(':')[0]
        head, = self.heads(['packages/daemon/go.mod'], go_work=False)
        self.assertEqual({*self.TESTS, self.LEGIOND}, self.selected(head, 'packages/daemon', self.WEB, legiond))
        self.assertIn(f"::error::Bazel's graph shows no path from //packages/daemon:go.mod to ['{self.LEGIOND}']",
                      self.last.stderr)

    def test_a_graph_that_loses_a_test_still_selects_it(self):
        legiond = self.LEGIOND[2:].partition(':')[0]
        head, = self.heads(['packages/contracts/src/a.ts'], heavy=False)
        self.assertEqual({*self.TESTS, self.LEGIOND},
                         self.selected(head, 'packages/contracts', self.WEB, legiond))

    def test_a_graph_without_a_loaded_file_stops_the_selection(self):
        head, = self.heads(['packages/contracts/src/a.ts'], loads=False)
        failed = self.selected(head, 'packages/contracts', self.WEB, fails=True)
        self.assertIn('Bazel named no .bzl file', failed.stderr)

    def test_the_graph_of_a_base_serves_each_selection_on_that_base(self):
        head, = self.heads(['packages/contracts/src/a.ts'])
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        cache = Path(holder.name) / 'graph.json'
        self.env['LEGION_DISPATCH_GRAPH'] = str(cache)
        readers = {'heavy_bodies_digests_test', 'typecheck_app', 'bun_test_web_main_list'}
        self.assertEqual(readers, self.selected(head, 'packages/contracts', self.WEB))
        (self.workspace / 'graph').unlink()
        self.assertEqual(readers, self.selected(head, 'packages/contracts', self.WEB))
        graph = json.loads(cache.read_text())
        for other, reason in ((dict(graph, key='0' * 64), 'has other inputs than the commit'),
                              (dict(graph, reads={**graph['reads'], 'objects': '0' * 64, 'digest': '0' * 64}),
                               'a file that a repository rule read had other content')):
            with self.subTest(reason=reason):
                cache.write_text(json.dumps(other))
                self.assertIn(reason, self.selected(head, 'packages/contracts', self.WEB, fails=True).stderr)

    def test_the_kept_graph_names_the_files_that_repository_rules_read_without_their_objects(self):
        # Main keeps a graph for most of its pushes, and the objects of the files that repository rules read would be
        # most of its size. A commit with the same key has the same paths, so their mask and one digest serve.
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        cache = Path(holder.name) / 'graph.json'
        self.env['LEGION_DISPATCH_GRAPH'] = str(cache)
        self.heads(['packages/contracts/src/a.ts'])
        kept = self.keep()
        self.assertEqual(0, kept.returncode, kept.stderr)
        pins = self.git('rev-parse', f'{self.base}:packages/envoy/scripts/dispatch-build-pins.txt')
        self.assertNotIn(pins, cache.read_text())
        self.assertEqual('true', self.run_graph('graph-saved').stdout.strip())
        checked = self.check()
        self.assertEqual(0, checked.returncode, checked.stderr)

    def test_a_graph_serves_a_commit_whose_go_files_differ_only_in_code_and_then_holds_its_objects(self):
        # The vet tags take a Go file only through its build constraint, so the graph serves such a commit, and the
        # file that main keeps for that commit then holds its objects: a selection on it reads no Go file.
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        cache = Path(holder.name) / 'graph.json'
        self.env['LEGION_DISPATCH_GRAPH'] = str(cache)
        code, = self.heads(lambda: self.write(self.APP, 'package app\n\nfunc f() {}\n'))
        kept = self.keep()
        self.assertEqual(0, kept.returncode, kept.stderr)
        before = json.loads(cache.read_text())['reads']
        self.assertEqual('true', self.run_graph('graph-saved', code).stdout.strip())
        after = json.loads(cache.read_text())['reads']
        self.assertNotEqual(before['objects'], after['objects'])
        self.assertEqual({**before, 'objects': after['objects']}, after)
        self.assertEqual('true', self.run_graph('graph-saved', code).stdout.strip())
        self.assertEqual(after, json.loads(cache.read_text())['reads'])
        (self.workspace / 'graph').unlink()
        legiond = self.LEGIOND[2:].partition(':')[0]
        self.assertEqual({self.LEGIOND}, self.selected(code, 'packages/daemon/internal/app', legiond))

    def test_the_key_takes_a_go_file_as_the_vet_tag_matrix_reads_it(self):
        # @legion_vet_tags writes what bazel/go/vet_tag_matrix.py prints for the Go files. So where the graph holds two
        # versions of a file the same, the matrix prints the same tag sets for them.
        selector = runpy.run_path(str(SCRIPT))
        reader = selector['vet_tag_reader'](MATRIX.read_bytes())
        base = 'package app\n'
        versions = {
            # name: (text, the graph holds it as the base)
            'code': ('package app\n\nfunc f() {}\n', True),
            'a package comment': ('// Package app runs.\npackage app\n', True),
            'a licence block': ('/* licence */\npackage app\n', True),
            'a look-alike of the directive': ('//go:buildable e2e\n\npackage app\n', True),
            'a directive inside a block comment': ('/*\n//go:build !e2e\n*/\npackage app\n', True),
            'a directive after the package clause': ('package app\n\n//go:build !e2e\n', True),
            'a byte-order mark': ('\ufeffpackage app\n', True),
            'a directive': ('//go:build !e2e\n\npackage app\n', False),
            'a directive after a licence block': ('/* licence */\n//go:build !e2e\n\npackage app\n', False),
            'an old directive': ('// +build !e2e\n\npackage app\n', False),
            'a directive that the matrix refuses': ('//go:build goexperiment.x\n\npackage app\n', False),
            'no UTF-8': (b'// \xff\npackage app\n', False),
        }

        def tag_sets(data):
            with tempfile.TemporaryDirectory() as temp:
                source = Path(temp, 'app.go')
                source.write_bytes(data)
                Path(temp, 'request.json').write_text(json.dumps({'m': {
                    'tags': ['e2e'], 'files': [str(source)], 'platforms': [['linux', 'amd64'], ['darwin', 'arm64']],
                    'release': 27}}))
                printed = subprocess.run([sys.executable, '-I', str(MATRIX), 'request.json'], cwd=temp,
                                         capture_output=True)
                return printed.returncode, printed.stdout

        def taken(data):
            return selector['go_constraint'](reader, 'app.go', data)

        differ = set()
        for name, (text, same) in versions.items():
            data = text if isinstance(text, bytes) else text.encode()
            with self.subTest(name):
                self.assertEqual(same, taken(data) == taken(base.encode()))
                if same:
                    self.assertEqual(tag_sets(base.encode()), tag_sets(data))
                elif tag_sets(base.encode()) != tag_sets(data):
                    differ.add(name)
        # The comparison can fail: these versions change what the matrix prints.
        self.assertLessEqual({'a directive', 'an old directive', 'no UTF-8'}, differ)

    def test_the_graph_that_main_keeps_serves_each_selection_on_its_commit(self):
        head, = self.heads(['packages/contracts/src/a.ts'])
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        cache = Path(holder.name) / 'dispatch-graph' / 'graph.json'
        unnamed = self.keep()
        self.assertIn('LEGION_DISPATCH_GRAPH names no file', unnamed.stderr)
        self.env['LEGION_DISPATCH_GRAPH'] = str(cache)
        kept = self.keep()
        self.assertEqual(0, kept.returncode, kept.stderr)
        self.assertEqual(self.base, json.loads(cache.read_text())['base'])
        (self.workspace / 'graph').unlink()
        checked = self.check()
        self.assertEqual(0, checked.returncode, checked.stderr)
        readers = {'heavy_bodies_digests_test', 'typecheck_app', 'bun_test_web_main_list'}
        self.assertEqual(readers, self.selected(head, 'packages/contracts', self.WEB))

    def test_a_kept_graph_serves_each_commit_with_its_inputs_and_no_other(self):
        selector = (self.root / '.github/scripts/ci-required.py').read_text()

        def edit(path, data='changed'):
            return lambda: self.write(path, data)

        cases = {
            # name: (change, same key, the kept graph serves the commit)
            'a source file': (edit('packages/contracts/src/a.ts'), True, True),
            'a document': (edit('packages/contracts/README.md'), True, True),
            'a BUILD file': (edit('packages/contracts/BUILD.bazel'), False, False),
            'a .bzl file': (edit('macros/bun/defs.bzl'), False, False),
            'MODULE.bazel': (edit('MODULE.bazel', self.MODULE + '# changed\n'), False, False),
            'MODULE.bazel.lock': (edit('MODULE.bazel.lock'), False, False),
            '.bazelrc': (edit('.bazelrc'), False, False),
            '.bazelversion': (edit('.bazelversion'), False, False),
            'go.work': (edit('go.work'), False, False),
            'a go.mod file': (edit('packages/daemon/go.mod'), False, False),
            'a go.sum file': (edit('packages/daemon/go.sum'), False, False),
            'a file that a module file labels': (edit('bazel/deb/shells.lock.json'), False, False),
            'a path that a module file names': (edit('packages/test-fixtures/allow.json'), False, False),
            'a file that a module extension labels': (edit('bazel/runtime.lock.json'), False, False),
            'this script': (edit('.github/scripts/ci-required.py', selector + '# changed\n'), False, False),
            'an added file': (edit('packages/contracts/src/b.ts'), False, False),
            'a deleted file': (lambda: (self.root / 'packages/contracts/README.md').unlink(), False, False),
            'a mode': (lambda: (self.root / 'packages/contracts/src/a.ts').chmod(0o755), False, False),
            'a file that a repository rule read': (edit('packages/envoy/scripts/dispatch-build-pins.txt'), True, False),
            'the code of a Go file that the vet tags alone read': (edit(self.APP, 'package app\n\nfunc f() {}\n'),
                                                                   True, True),
            'the build constraint of a Go file that the vet tags alone read': (
                edit(self.APP, '//go:build linux\n\npackage app\n'), True, False),
            'the code of a Go file that another repository rule read too': (
                edit(self.EXTRA, 'package app\n\nfunc f() {}\n'), True, False),
            'the reader of the build constraints': (
                edit('bazel/go/vet_tag_matrix.py', MATRIX.read_text() + '# changed\n'), True, False),
        }
        commits = dict(zip(cases, self.heads(*(change for change, _, _ in cases.values()))))
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        self.env['LEGION_DISPATCH_GRAPH'] = str(Path(holder.name) / 'graph.json')
        kept = self.keep()
        self.assertEqual(0, kept.returncode, kept.stderr)
        key = self.run_graph('graph-key').stdout.strip()
        self.assertRegex(key, '^[0-9a-f]{64}$')
        self.assertEqual('true', self.run_graph('graph-saved').stdout.strip())
        for name, (_, same_key, serves) in cases.items():
            with self.subTest(name):
                self.assertNotEqual(self.base, commits[name])
                self.assertEqual(same_key, key == self.run_graph('graph-key', commits[name]).stdout.strip())
                self.assertEqual(str(serves).lower(), self.run_graph('graph-saved', commits[name]).stdout.strip())

    def test_a_graph_needs_what_repository_rules_read(self):
        head, = self.heads(['packages/contracts/src/a.ts'], markers=False)
        failed = self.selected(head, 'packages/contracts', self.WEB, fails=True)
        self.assertIn('Bazel left no repository marker', failed.stderr)

    def test_a_graph_that_records_no_read_of_the_pins_selects_every_test_of_the_graph(self):
        legiond = self.LEGIOND[2:].partition(':')[0]
        head, = self.heads(['packages/contracts/src/a.ts'], reads=False)
        unread = "Bazel recorded no read of ['packages/envoy/scripts/dispatch-build-pins.txt'] by a repository rule"
        self.assertEqual({*self.TESTS, self.LEGIOND}, self.selected(head, 'packages/contracts', self.WEB, legiond))
        self.assertIn(f'::error::{unread}', self.last.stderr)
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        self.env['LEGION_DISPATCH_GRAPH'] = str(Path(holder.name) / 'graph.json')
        self.assertEqual(0, self.keep().returncode)
        checked = self.check()
        self.assertNotEqual(0, checked.returncode)
        self.assertIn(unread, checked.stderr)


class SelectionGuardTest(RequiredFixture):
    def test_medium_selects_every_admit_shard(self):
        package = 'packages/daemon/internal/admit'
        self.write(f'{package}/BUILD.bazel')
        self.base = self.commit()
        self.write(f'{package}/admit.go')
        self.write('docs/testing.md')
        labels = [f'//{package}:admit_test', *(
            f'//{package}:admit_test_shard_{number}' for number in range(2, 9)
        )]
        rows = '\n'.join([f'source file //{package}:BUILD.bazel', *(
            f'go_test rule {label}' for label in reversed(labels)
        )])
        result = self.select(self.commit(), rows, mode=('medium',))
        self.assertEqual(result.stdout.splitlines(), labels)
        query = (self.root / 'query').read_text()
        self.assertIn('attr(size, "^medium$"', query)
        self.assertIn(f'set(//{package}:*)', query)

    def test_medium_reports_each_target_the_train_pod_cannot_run(self):
        self.write('pkg/changed.go')
        head = self.commit()
        rows = '''source file //pkg:BUILD.bazel
go_test rule //pkg:userns_test_shard_2
go_test rule //pkg:docker_test
go_test rule //pkg:native_test
go_test rule //pkg:userns_test
'''
        tags = {
            '//pkg:docker_test': ['requires-docker'],
            '//pkg:userns_test': ['requires-userns'],
            '//pkg:userns_test_shard_2': ['requires-userns'],
        }
        result = self.select(head, rows, tags=tags, mode=('medium',))
        self.assertEqual(result.stdout.splitlines(), ['//pkg:native_test'])
        self.assertIn('Not run in train pod: //pkg:docker_test (requires-docker)', result.stderr)
        self.assertIn('Not run in train pod: //pkg:userns_test (requires-userns)', result.stderr)
        self.assertIn('Not run in train pod: //pkg:userns_test_shard_2 (requires-userns)', result.stderr)
        self.assertIn('Medium: 1 targets', result.stderr)

        larger = self.select(head, rows, tags=tags, mode=('larger',))
        self.assertEqual(larger.stdout.splitlines(), [
            '//pkg:docker_test', '//pkg:native_test', '//pkg:userns_test', '//pkg:userns_test_shard_2',
        ])
        self.assertNotIn('Not run in train pod', larger.stderr)

    def test_medium_skips_a_docs_only_change_even_when_root_has_medium_tests(self):
        self.write('docs/testing.md')
        rows = 'source file //:BUILD.bazel\ntool_harness_test rule //:release_push_test\n'
        result = self.select(self.commit(), rows, mode=('medium',))
        self.assertEqual(result.stdout, '')
        self.assertIn('Medium: 0 targets', result.stderr)
        self.assertNotIn('UNKNOWN', result.stderr)
        self.assertFalse((self.root / 'query').exists())

    def test_medium_empty_query_cannot_pass_without_package_evidence(self):
        self.write('pkg/changed.go')
        result = self.select(self.commit(), mode=('medium',), fails=True)
        self.assertIn('UNKNOWN:', result.stderr)
        self.assertIn("Bazel did not enumerate packages: ['pkg']", result.stderr)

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


class NativeVetTest(RequiredFixture):
    def setUp(self):
        super().setUp()
        self.write('go.work', 'go 1.30.1\n')
        self.base = self.commit()

    def test_a_directory_with_a_go_suffix_does_not_require_native_vet(self):
        self.write('scripts/new-module/go.mod', 'module example.com/new-module\n')
        self.write('scripts/new-module/x.go/fixture')
        self.base = self.commit()
        build = 'source file //scripts:BUILD\n'
        self.write('scripts/new-module/readme')
        without_go = self.commit()
        self.write('scripts/new-module/real.go', 'package newmodule\n')
        with_go = self.commit()
        self.git('checkout', '-q', '--detach', without_go)
        self.comparison(build)
        self.assertEqual('', self.select(without_go, build).stdout)
        self.git('checkout', '-q', '--detach', with_go)
        result = self.select(with_go, build, fails=True)
        self.assertIn("Go module 'scripts/new-module' needs vet coverage", result.stderr)
        self.assertIn('scripts/new-module/real.go', result.stderr)
