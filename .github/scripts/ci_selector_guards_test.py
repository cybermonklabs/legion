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


class DispatchGraphTest(RequiredFixture):
    WEB = 'packages/dispatch'
    BUS = 'packages/envoy/internal/bus'
    TESTS = ('bun_test_web_main_list', 'e2e_embedder', 'heavy_bodies_digests_test', 'lint', 'typecheck_app')

    def setUp(self):
        super().setUp()
        self.write('.github/scripts/ci-required.py', assigned(
            selector_text('//scripts:known_failure'), 'DISPATCH_TEST_INPUTS',
            "{'packages/contracts': {'heavy_bodies_digests_test'}}"))
        for path in (f'{self.WEB}/BUILD.bazel', 'packages/contracts/BUILD.bazel', 'packages/contracts/src/a.ts',
                     'packages/contracts/README.md', f'{self.BUS}/BUILD.bazel', f'{self.BUS}/server.sql',
                     'packages/envoy/accesswire/BUILD.bazel', 'packages/envoy/accesswire/wire.sql',
                     'macros/bun/BUILD.bazel', 'macros/bun/defs.bzl'):
            self.write(path)
        self.base = self.commit()

    def heads(self, *changes, heavy_reads='//packages/contracts:srcs'):
        heads = []
        for change in changes:
            self.git('checkout', '-q', '--detach', self.base)
            for path in change:
                self.write(path, 'changed')
            heads.append(self.commit())
        self.workspace = self.comparison('')

        def rule(name, kind, *inputs):
            return {'type': 'RULE', 'rule': {'name': name, 'ruleClass': kind, 'ruleInput': list(inputs)}}

        def source(name):
            return {'type': 'SOURCE_FILE', 'sourceFile': {'name': name}}

        web, bus = f'//{self.WEB}', f'//{self.BUS}'
        entries = [
            rule(f'{web}:heavy_bodies_digests_test', 'sh_test', *([heavy_reads] if heavy_reads else [])),
            rule(f'{web}:typecheck_app', 'sh_test', f'{web}:web_srcs', '@npm//:typescript'),
            rule(f'{web}:bun_test_web_main_list', 'sh_test', f'{web}:web_srcs'),
            rule(f'{web}:web_srcs', 'filegroup', '//packages/contracts:srcs'),
            rule(f'{web}:e2e_embedder', 'sh_test', f'{bus}:server'),
            rule(f'{web}:lint', 'sh_test'),
            {'type': 'GENERATED_FILE', 'generatedFile': {'name': f'{bus}:server', 'generatingRule': f'{bus}:build'}},
            rule(f'{bus}:build', 'genrule', f'{bus}:server.sql'),
            rule('//packages/contracts:srcs', 'filegroup', '//packages/contracts:src/a.ts'),
            source('//packages/contracts:src/a.ts'), source(f'{bus}:server.sql'), source('//macros/bun:defs.bzl'),
            source('@rules_go//go:def.bzl'),
        ]
        (self.workspace / 'graph').write_text(''.join(json.dumps(entry) + '\n' for entry in entries))
        return heads

    def selected(self, head, *pool, fails=False):
        self.git('checkout', '-q', '--detach', head)
        rows = ''.join(f'source file //{package}:BUILD.bazel\n' for package in pool)
        if self.WEB in pool:
            rows += ''.join(f'sh_test rule //{self.WEB}:{name}\n' for name in self.TESTS)
        self.results(rows, path=self.workspace / 'results')
        result = self.select(head, rows, fails=fails)
        self.last = result
        if fails:
            return result
        return {line.partition(':')[2] for line in result.stdout.splitlines() if line.startswith(f'//{self.WEB}:')}

    def keep(self):
        script = self.workspace / '.github/scripts/ci-required.py'
        return subprocess.run([sys.executable, '-I', script, 'graph', self.base], env=self.env, cwd=self.workspace,
                              capture_output=True, text=True)

    def test_the_graph_selects_each_dispatch_test_that_reads_a_changed_file(self):
        contracts = 'packages/contracts'
        source, added, readme, wire, server, macro = self.heads(
            [f'{contracts}/src/a.ts'], [f'{contracts}/src/b.ts'], [f'{contracts}/README.md'],
            ['packages/envoy/accesswire/wire.sql'], [f'{self.BUS}/server.sql'], ['macros/bun/defs.bzl'])
        readers = {'heavy_bodies_digests_test', 'typecheck_app', 'bun_test_web_main_list'}
        for head, pool, expected in (
            (source, (contracts, self.WEB), readers),
            (added, (contracts, self.WEB), readers),
            (readme, (contracts,), set()),
            (wire, ('packages/envoy/accesswire',), set()),
            (server, (self.BUS, self.WEB), {'e2e_embedder'}),
            (macro, ('macros/bun', self.WEB, 'scripts'), set(self.TESTS)),
        ):
            with self.subTest(pool=pool, expected=expected):
                self.assertEqual(expected, self.selected(head, *pool))

    def test_a_graph_that_loses_a_reader_the_table_names_selects_every_dispatch_test(self):
        head, = self.heads(['packages/contracts/src/a.ts'], heavy_reads=None)
        broken = "['//packages/dispatch:heavy_bodies_digests_test'], which DISPATCH_TEST_INPUTS says read it"
        self.assertEqual(set(self.TESTS), self.selected(head, 'packages/contracts', self.WEB))
        self.assertIn(f"::error::Bazel's graph shows no input in //packages/contracts for {broken}", self.last.stderr)
        holder = tempfile.TemporaryDirectory()
        self.addCleanup(holder.cleanup)
        self.env['LEGION_DISPATCH_GRAPH'] = str(Path(holder.name) / 'graph.json')
        kept = self.keep()
        self.assertNotEqual(0, kept.returncode)
        self.assertIn(broken, kept.stderr)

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
        cache.write_text(json.dumps(dict(graph, base='0' * 40)))
        self.selected(head, 'packages/contracts', self.WEB, fails=True)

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
        readers = {'heavy_bodies_digests_test', 'typecheck_app', 'bun_test_web_main_list'}
        self.assertEqual(readers, self.selected(head, 'packages/contracts', self.WEB))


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
