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
QUERY_BAZEL = '#!' + sys.executable + r'''
import json
import re
import sys
from pathlib import Path

rules = json.loads(Path(__file__).with_name('bazel-rules.json').read_text())
files = [arg for arg in sys.argv[1:] if arg.startswith('--query_file=')]
args = [Path(arg.partition('=')[2]).read_text().strip() if arg in files else arg for arg in sys.argv[1:]]
Path('query').write_text('\n'.join(args) + '\n')
query = args[-1]
# A query of labels comes in one file and in no argument beside it, as Bazel takes a --query_file.
if 'let pool' in query and (len(files) != 1 or sys.argv[-1] != files[0] or
                            any('let pool' in arg for arg in sys.argv[1:-1])):
    sys.exit('A query of labels must come in one --query_file and in no argument')
if query == '//... + buildfiles(//...:*)':
    for build in sorted(Path().rglob('BUILD*')):
        if build.name in ('BUILD', 'BUILD.bazel') and build.is_file():
            package = '' if build.parent == Path() else build.parent.as_posix()
            print(json.dumps({'type': 'SOURCE_FILE', 'sourceFile': {'name': f'//{package}:{build.name}'}}))
    sys.exit()
pool = re.search(r'set\(([^)]*)\)', query)[1]
for package in re.findall(r'//([^\s:]*):\*', pool):
    print(json.dumps({'type': 'SOURCE_FILE', 'sourceFile': {'name': f'//{package}:BUILD.bazel'}}))
    for kind, name, tags in rules.get(package, []):
        print(json.dumps({'type': 'RULE', 'rule': {'name': f'//{package}:{name}', 'ruleClass': kind,
                                                   'attribute': [{'name': 'tags', 'stringListValue': tags}]}}))
for label, name, sizes in (('//:gazelle_test', 'gazelle', 'attr(size, "^small$"'),
                           ('//packages/envoy/internal/dispatch/architecture/notes:notes_front_matter_test', 'notes',
                            'attr(size,')):
    found = Path(__file__).with_name(name)
    if label in pool.split() and sizes in query and found.is_file() and found.read_text().strip():
        print(found.read_text().strip())
'''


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
                        BAZEL=str(self.root / 'bazel'))
        for name in ('GITHUB_WORKSPACE', 'GITHUB_ACTIONS', 'LEGION_TARGET_BAZEL', 'LEGION_VET_STATUS_FD',
                     'LEGION_BUILD_SERVICE', 'ACTIONS_ID_TOKEN_REQUEST_URL'):
            self.env.pop(name, None)
        self.git('init', '-q')
        self.git('config', 'user.email', 'test@example.com')
        self.git('config', 'user.name', 'test')
        self.write('bazel', r'''#!/bin/sh
set -eu
# The selector passes a query of labels in a file, and in no argument beside it: read it as the last argument.
query_files=0
for arg do
    case $arg in --query_file=*) query_files=$((query_files + 1)); set -- "$@" "$(cat "${arg#--query_file=}")" ;; esac
done
case "$*" in
    *'let pool'*)
        if [ "$query_files" != 1 ] || [ "$(printf '%s\n' "$@" | grep -c 'let pool')" != 1 ]; then
            echo 'A query of labels must come in one --query_file and in no argument' >&2
            exit 2
        fi
        ;;
esac
printf "%s\n" "$@" > query
emit() {
    rows=$(cat "$1")
    if [ -n "$rows" ]; then printf '%s\n' "$rows"; fi
}
case "$*" in
    *'buildfiles(//...:*)')
        printf "%s\n" "$@" > graph-query
        if [ -f graph ]; then emit graph; else emit results; fi
        exit "${GRAPH_STATUS:-${STATUS:-0}}"
        ;;
    *'attr(size,'*)
        emit results
        # The tested commit's rows of readers, for a query of small tests that names the reader's package.
        if [ -f readers ]; then
            case "$*" in
                *'attr(size, "^small$"'*)
                    while IFS= read -r row || [ -n "$row" ]; do
                        label=${row#*'"name": "//'}
                        case "$*" in *"//${label%%:*}:*"*) printf '%s\n' "$row" ;; esac
                    done < readers
                    ;;
            esac
        fi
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

    def graph(self, workspace, packages, rules):
        """The comparison base's graph (ci-required.py's READER_GRAPH): a BUILD file of each package, and each rule as
        its class, label, inputs, outputs, size (None for a rule without one) and tags."""
        rows = [{'type': 'SOURCE_FILE', 'sourceFile': {'name': f'//{package}:BUILD.bazel'}} for package in packages]
        for kind, label, inputs, outputs, size, tags in rules:
            attributes = [{'name': 'tags', 'stringListValue': tags}]
            if size:
                attributes.append({'name': 'size', 'stringValue': size})
            rows.append({'type': 'RULE', 'rule': {'name': label, 'ruleClass': kind, 'attribute': attributes,
                                                  'ruleInput': inputs, 'ruleOutput': outputs}})
        self.write(workspace / 'graph', ''.join(json.dumps(row) + '\n' for row in rows))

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

    def test_a_build_file_that_comes_or_goes_changes_the_packages_that_give_and_take_its_files(self):
        # The inputs of Bazel's graphs: a changed file of its package, or a whole package where the change can alter
        # each of its targets.
        inputs = runpy.run_path(str(SCRIPT))['changed_inputs']
        self.write('lib/BUILD.bazel')
        self.write('lib/a.go')
        self.write('lib/sub/b.go')
        base = self.commit()
        cases = (
            ('a changed file', lambda: self.write('lib/a.go', 'changed'), {('lib', 'a.go')}),
            ('an added file', lambda: self.write('lib/c.go'), {('lib', None)}),
            ('a new package', lambda: self.write('lib/sub/BUILD.bazel'), {('lib', None), ('lib/sub', None)}),
            ('a removed package', lambda: (self.root / 'lib/sub/BUILD.bazel').unlink(),
             {('lib/sub', None), ('lib', None)}),
        )
        with contextlib.chdir(self.root):
            for name, change, expected in cases:
                with self.subTest(change=name):
                    change()
                    head = self.commit()
                    self.assertEqual(expected, inputs(base, head)[-2])
                    base = head

    def test_broker_check_follows_the_dispatch_client_and_its_live_fixture(self):
        broker = '//scripts:dispatch_broker_role_test'
        proof = '//scripts:proof_selection_test'
        self.results(f'source file //scripts:BUILD\nsh_test rule {broker}\nsh_test rule {proof}\nsh_test rule //scripts:other',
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
            (fixture, daemon_rows, [broker, proof]),
            (both, daemon_rows, [broker, proof]),
            (unrelated, daemon_rows + 'source file //:BUILD.bazel\n', [proof]),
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
                self.assertEqual(expected, related({package}, {lean: '100644'}, set(), False))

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
                self.assertEqual(expected, selector['related_targets']({changed}, definitions, set(), False))
                self.assertEqual(bool(expected), selector['changes_envoy_module']({changed}))

    def test_a_change_of_dispatchs_document_or_of_the_daemon_selects_the_document_test(self):
        related = runpy.run_path(str(SCRIPT))['related_targets']
        client = 'packages/daemon/internal/dispatch'
        check = {f'//{client}:api_document_test'}
        for package in ('packages/contracts', 'packages/envoy/internal/contracts', 'packages/envoy/steprecord',
                        'packages/envoy/dispatchwire/report', 'packages/daemon', 'packages/daemon/internal/daemon', client):
            with self.subTest(package=package):
                self.assertLessEqual(check, related({package}, {client: '100644'}, set(), False))
                self.assertEqual(set(), related({package}, {}, set(), False))
        for package in ('packages/contracts-old', 'packages/daemonx', 'packages/envoy/dispatchbody', 'packages', ''):
            with self.subTest(package=package):
                self.assertEqual(set(), related({package}, {client: '100644'}, set(), False))

    def test_a_route_that_an_api_document_gains_or_loses_selects_the_tests_that_hold_the_documents(self):
        contracts = 'packages/contracts'
        readers = {
            'packages/envoy/cmd/dispatch': ['openapi_check', 'openapi_hooks_check'],
            'packages/envoy/cmd/merge-bot-check': ['merge-bot-check_test'],
            'packages/pi-legion': ['bun_test_controller_p0_api_fields'],
            'scripts/search-measure': ['unittest_measure_test'],
        }
        routes = contracts + '/schemas/dispatch-openapi-v2/paths/%2Fapi%2Fv2%2F'
        internal = contracts + '/schemas/dispatch-openapi-internal/paths/%2Fapi%2Finternal%2F'
        for package in (contracts, *readers):
            self.write(package + '/BUILD.bazel')
        self.write(routes + 'old.json')
        self.base = self.commit()
        self.write(routes + 'new.json')
        gained = self.commit()
        self.git('checkout', '-q', '--detach', self.base)
        self.write(internal + 'new.json')
        gained_internal = self.commit()
        self.git('checkout', '-q', '--detach', self.base)
        (self.root / (routes + 'old.json')).unlink()
        lost = self.commit()
        tests = [f'//{package}:{name}' for package, names in readers.items() for name in names]
        schemas = '//packages/pi-legion:bun_test_schemas_at_import'
        rows = ''.join(f'source file //{package}:BUILD.bazel\n' for package in (contracts, *readers))
        rows += ''.join(f'sh_test rule {label}\n' for label in (*tests, schemas, '//packages/pi-legion:other_test'))
        self.comparison(rows)
        for change, head in (('gained', gained), ('gained under /api/internal', gained_internal), ('lost', lost)):
            with self.subTest(change=change):
                self.git('checkout', '-q', '--detach', head)
                self.assertEqual(sorted([*tests, schemas]), self.select(head, rows).stdout.splitlines())

    def test_a_change_of_an_api_handler_alone_selects_no_test_that_holds_the_documents(self):
        handlers = 'packages/envoy/internal/dispatch/api/checks'
        census = 'packages/envoy/internal/dispatch/api/tests/issues'
        for package in (handlers, census, 'packages/envoy/cmd/dispatch', 'packages/envoy/cmd/merge-bot-check',
                        'packages/pi-legion', 'scripts/search-measure'):
            self.write(package + '/BUILD.bazel')
        self.write(handlers + '/route.go')
        self.base = self.commit()
        self.write(handlers + '/route.go', 'changed')
        head = self.commit()
        rows = ''.join(f'source file //{package}:BUILD.bazel\n' for package in (handlers, census))
        rows += f'go_test rule //{census}:issue_key_census_test\n'
        self.comparison(rows)
        self.assertEqual(['//:gazelle_test', f'//{census}:issue_key_census_test', '//packages/envoy:go_vet_darwin',
                          '//packages/envoy:go_vet_linux'],
                         self.select(head, rows).stdout.splitlines())

    def test_a_change_of_dispatchs_routes_selects_the_test_of_the_served_ones(self):
        related = runpy.run_path(str(SCRIPT))['related_targets']
        api = 'packages/envoy/internal/dispatch/api'
        routes = api + '/tests/routes'
        for package, expected in (
            (api, True), (api + '/core', True), (api + '/issues', True), (api + '/legion', True), (routes, True),
            ('packages/envoy/internal/dispatch/routes', True), (api + 'refusal', False),
            ('packages/envoy/internal/dispatch', False), ('packages/envoy/cmd/dispatch', True),
            ('packages/envoy/internal/dispatch/app', True), ('packages/envoy/internal/dispatch/platform/routing', True),
            ('packages/envoy/internal/dispatch/platform', False),
            ('packages/envoy/cmd/dispatch-seed', False),
        ):
            with self.subTest(package=package):
                self.assertEqual({f'//{routes}:no_database_test'} if expected else set(),
                                 related({package}, {routes: '100644'}, set(), False))

    def reader_fixture(self):
        """Four packages of the comparison base: a library, tests of two other packages that build from it, directly
        and through a generated file of their own package (a name that a query quotes), and a package with a test that
        reads that generated file from a third package and a test that reads nothing of the library. Each head changes
        the library's package."""
        topology, second, table, other = ('packages/envoy/topology', 'packages/envoy/internal/topology',
                                          'packages/envoy/internal/table+gen', 'packages/envoy/internal/other')
        for package in (topology, second, table, other):
            self.write(package + '/BUILD.bazel')
        for path in (topology + '/topology.go', topology + '/README.md', other + '/other.go'):
            self.write(path)
        self.base = self.commit()
        heads = {}
        for name, change in (('changed', lambda: self.write(topology + '/topology.go', 'changed')),
                             ('deleted', lambda: (self.root / topology / 'topology.go').unlink()),
                             ('added', lambda: self.write(topology + '/added.go')),
                             ('build', lambda: self.write(topology + '/BUILD.bazel', 'changed')),
                             ('read by no rule', lambda: self.write(topology + '/README.md', 'changed'))):
            self.git('checkout', '-q', '--detach', self.base)
            change()
            heads[name] = self.commit()
        library = f'//{topology}:topology'
        rules = [
            ('go_library', library, [f'//{topology}:topology.go'], [], None, []),
            ('go_test', f'//{topology}:topology_test', [library], [], 'small', []),
            ('go_test', f'//{second}:topology_second_part_test', [library], [], 'small', []),
            ('go_test', f'//{second}:by_hand_test', [library], [], 'small', ['manual']),
            ('go_test', f'//{second}:topology_medium_test', [library], [], 'medium', []),
            ('genrule', f'//{table}:table', [library], [f'//{table}:table.txt'], None, []),
            ('sh_test', f'//{table}:table_test', [f'//{table}:table.txt'], [], 'small', []),
            ('go_test', f'//{other}:other_test', [f'//{other}:other.go'], [], 'small', []),
            ('sh_test', f'//{other}:through_table_test', [f'//{table}:table.txt'], [], 'small', []),
        ]
        return heads, (topology, second, table, other), rules

    def test_a_change_selects_the_small_tests_of_other_packages_that_build_from_it(self):
        # PR #18388 changed //packages/envoy/topology, and the required check did not run
        # //packages/envoy/internal/topology:topology_second_part_test, which builds from it. main then failed that test.
        heads, (topology, second, table, other), rules = self.reader_fixture()
        own = f'source file //{topology}:BUILD.bazel\ngo_test rule //{topology}:topology_test\n'
        workspace = self.comparison(own)
        self.graph(workspace, (topology, second, table, other), rules)
        readers = [f'//{second}:topology_second_part_test', f'//{table}:table_test']
        # Bazel lists these rows only for a query that names the reader's package.
        reader_rows = ''.join(f'source file //{package}:BUILD.bazel\n' for package in (second, table)) + ''.join(
            f'{kind} rule {label}\n' for kind, label, *_ in rules if kind.endswith('_test') and
            label.startswith((f'//{second}:', f'//{table}:')))
        vets = ['//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux']
        tested = [f'//{topology}:topology_test', *vets]
        manual = {f'//{second}:by_hand_test': ['manual']}
        for path in ('readers', workspace / 'readers'):
            self.results(reader_rows, manual, path=path)
        for name, expected in (
            ('changed', ['//:gazelle_test', *readers, *tested]),
            ('deleted', ['//:gazelle_test', *readers, *tested]),
            ('added', ['//:gazelle_test', *readers, *tested]),
            ('build', ['//:gazelle_test', *readers, *tested]),
            ('read by no rule', tested),
        ):
            with self.subTest(change=name):
                self.git('checkout', '-q', '--detach', heads[name])
                result = self.select(heads[name], own, tags=manual)
                self.assertEqual(sorted(expected), result.stdout.splitlines())
                found = len(set(readers) & set(expected))
                self.assertIn(f"in Bazel's graph of the comparison base (9 rules, 5 small tests), outside the changed "
                              f'packages: {found}\n', result.stderr)
                # A test that reaches the library only through a third package's generated file is Main cache's.
                self.assertNotIn(f'//{other}:through_table_test', result.stderr)
                # The queries of the base and of the tested commit name a reader package whose name holds a plus in
                # quotes.
                for tree in (workspace, self.root) if found else ():
                    self.assertIn(f'"//{table}:*"', (tree / 'query').read_text())
                # The graph's rows hold each rule's inputs, outputs, size and tags, and a package that Bazel cannot
                # load does not stop the query.
                graph_query = (workspace / 'graph-query').read_text().splitlines()
                for flag in ('--keep_going', '--proto:rule_inputs_and_outputs', '--proto:output_rule_attrs=size,tags',
                             '//... + buildfiles(//...:*)'):
                    self.assertIn(flag, graph_query)
        # Bazel exits 3 where it could not load a package that the change does not touch: the selection goes on with
        # the rest of the graph. Any other failure of the query fails the selection.
        self.git('checkout', '-q', '--detach', heads['changed'])
        self.env['GRAPH_STATUS'] = '3'
        result = self.select(heads['changed'], own, tags=manual)
        self.assertEqual(sorted(['//:gazelle_test', *readers, *tested]), result.stdout.splitlines())
        self.assertIn("::warning::Bazel could not load every package of the comparison base's graph", result.stderr)
        self.env['GRAPH_STATUS'] = '2'
        self.select(heads['changed'], own, tags=manual, fails=True)
        del self.env['GRAPH_STATUS']
        # A reader that the tested commit makes manual is a demotion of a required test, as in its own package.
        self.git('checkout', '-q', '--detach', heads['changed'])
        self.results(reader_rows, {**manual, readers[0]: ['manual']}, path='readers')
        self.results(f'source file //{second}:BUILD.bazel\ngo_test rule {readers[0]}\n', path='present')
        result = self.select(heads['changed'], own, fails=True)
        self.assertIn(f'Required test is no longer small and nonmanual: {readers[0]}\n', result.stderr)
        self.assertEqual('', self.select(heads['changed'], f'source file //{topology}:BUILD.bazel\n',
                                         mode=('larger',)).stdout)

    def test_a_graph_that_lacks_a_changed_package_fails_the_selection(self):
        heads, (topology, second, table, other), rules = self.reader_fixture()
        workspace = self.comparison(f'source file //{topology}:BUILD.bazel\n')
        self.graph(workspace, (second, table, other), rules)
        self.git('checkout', '-q', '--detach', heads['changed'])
        result = self.select(heads['changed'], f'source file //{topology}:BUILD.bazel\n', fails=True)
        self.assertIn(f"Bazel's graph of the comparison base holds no BUILD file of the changed packages "
                      f"['{topology}']", result.stderr)

    def test_a_target_pattern_is_one_word_of_a_query(self):
        word = runpy.run_path(str(SCRIPT))['query_word']
        self.assertEqual('//a/b-c_d.e:*', word('//a/b-c_d.e:*'))
        self.assertEqual('"//a+b:*"', word('//a+b:*'))
        self.assertEqual("'//read\"er:*'", word('//read"er:*'))
        with self.assertRaises(SystemExit):
            word('//a"b\'c:*')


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
        self.assertIn('--lockfile_mode=error', query.splitlines())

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
        self.query_bazel({fence: [['sh_test', 'other_test', []]], 'tests/models': [['sh_test', 'model_test', []]]})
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
        self.write('bazel-rules.json', json.dumps(rules))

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
