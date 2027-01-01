import ast
import contextlib
import io
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile
import unittest
import unittest.mock
from unittest import mock


SCRIPT = Path(__file__).absolute().with_name('ci-required.py')
QUERY_BAZEL = '#!' + sys.executable + r'''
import json
import re
import sys
from pathlib import Path

rules = json.loads(Path(__file__).with_name('bazel-rules.json').read_text())
Path('query').write_text('\n'.join(sys.argv[1:]) + '\n')
with Path('queries').open('a') as log:
    log.write(json.dumps(sys.argv[1:]) + '\n')
pool = re.search(r'set\(([^)]*)\)', sys.argv[-1])[1]
for package in re.findall(r'//([^\s:]*):\*', pool):
    print(json.dumps({'type': 'SOURCE_FILE', 'sourceFile': {'name': f'//{package}:BUILD.bazel'}}))
    for kind, name, tags in rules.get(package, []):
        print(json.dumps({'type': 'RULE', 'rule': {'name': f'//{package}:{name}', 'ruleClass': kind,
                                                   'attribute': [{'name': 'tags', 'stringListValue': tags}]}}))
for label, name, sizes in (('//:gazelle_test', 'gazelle', 'attr(size, "^small$"'),
                           ('//packages/envoy/internal/dispatch/architecture/notes:notes_front_matter_test', 'notes',
                            'attr(size,')):
    found = Path(__file__).with_name(name)
    if label in pool.split() and sizes in sys.argv[-1] and found.is_file() and found.read_text().strip():
        print(found.read_text().strip())
'''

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

GRAPH_BAZEL = '#!' + sys.executable + r'''
import json
import re
import sys
from pathlib import Path

output = Path(f'{Path.cwd()}.output')
if sys.argv[1] == 'info':
    sys.exit(print(output))
graph, query = json.loads(Path('graph.json').read_text()), sys.argv[-1]
packages = None if 'deps(' in query else set(re.findall(r'//([^ :]*):\*', query))
(output / 'external').mkdir(parents=True, exist_ok=True)
with open(output / 'queries', 'a') as queries:
    print('whole' if packages is None else 'packages', file=queries)
for name, (loader, marker) in graph['repositories'].items():
    if packages is None or loader in packages:
        (output / f'external/@+_repo_rules+{name}.marker').write_text(marker)
for label, (kind, inputs) in graph['targets'].items():
    if packages is None or label[2:].partition(':')[0] in packages and label not in graph['lost']:
        rule = {'name': label, 'ruleClass': kind, 'ruleInput': inputs, 'attribute': [{'name': 'size', 'stringValue': 'small'}]}
        print(json.dumps({'type': 'RULE', 'rule': rule} if kind else {'type': 'SOURCE_FILE', 'sourceFile': {'name': label}}))
if packages is not None:
    sys.exit(graph['status'])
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
printf "%s\n" "$@" > query
emit() {
    rows=$(cat "$1")
    if [ -n "$rows" ]; then printf '%s\n' "$rows"; fi
}
case "$*" in
    *'let held = '*) ./rule-bazel "$@" ;;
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

    def results(self, rows, tags=None, *, path='results', members=None):
        entries = []
        for line in rows.splitlines():
            kind, _, label = line.rpartition(' ')
            if kind == 'source file':
                entry = {'type': 'SOURCE_FILE', 'sourceFile': {'name': label}}
            else:
                attrs = [{'name': 'tags', 'stringListValue': (tags or {}).get(label, [])}]
                if members and label in members:
                    attrs.append({'name': 'tests', 'stringListValue': members[label]})
                entry = {'type': 'RULE', 'rule': {'name': label, 'ruleClass': kind.removesuffix(' rule'), 'attribute': attrs}}
            entries.append(json.dumps(entry))
        self.write(path, '\n'.join(entries))

    def select(self, head, rows='', *, fails=False, tags=None, mode=(), pass_fds=(), members=None):
        self.results(rows, tags, members=members)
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
    MUTATED = 'packages/envoy/sub'
    ENVOY_VETS = ['//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux']

    def test_related_go_tests_select_each_numbered_member_through_their_old_name(self):
        grant, core, gcp = 'packages/envoy/natsgrant', 'packages/envoy/infra/core', 'packages/envoy/infra/gcp'
        for package in (grant, core, gcp):
            self.write(package + '/BUILD.bazel')
        self.write(grant + '/fixture')
        self.base = self.commit()
        self.write(grant + '/fixture', 'changed')
        head = self.commit()
        family = f'//{gcp}:gcp_test'
        core_test = f'//{core}:core_test'
        numbered = [f'{family}_shard_{index}' for index in range(1, 5)]
        sources = [f'source file //{package}:BUILD.bazel' for package in (grant, core, gcp)]
        common = sources + [f'sh_test rule {label}' for label in [core_test, *numbered[1:]]]
        self.comparison('\n'.join([*common, f'sh_test rule {family}']))
        rows = '\n'.join([*common, f'sh_test rule {numbered[0]}', f'test_suite rule {family}'])
        tags = {family: ['manual'], **{label: ['go-case-cap'] for label in numbered}}
        result = self.select(head, rows, tags=tags, members={family: numbered})
        self.assertEqual([core_test, *numbered, '//packages/envoy:go_vet_darwin',
                          '//packages/envoy:go_vet_linux'], result.stdout.splitlines())
        self.results(f'source file //{gcp}:BUILD.bazel\ntest_suite rule {family}', tags, path='present')
        result = self.select(head, rows, fails=True, tags=tags, members={family: numbered[1:]})
        self.assertIn(f'Required test is no longer small and nonmanual: {family}', result.stderr)

    def test_the_first_shards_of_a_small_test_preserve_its_required_coverage(self):
        family = '//pkg:fixture_test'
        numbered = [f'{family}_shard_{index}' for index in (1, 2)]
        source = 'source file //pkg:BUILD.bazel'
        self.write('pkg/old', 'changed')
        head = self.commit()
        self.comparison(f'{source}\nsh_test rule {family}', {family: ['go-case-cap']})
        tags = {family: ['manual'], **{label: ['go-case-cap'] for label in numbered}}
        self.results(f'{source}\ntest_suite rule {family}', tags, path='present')
        rows = '\n'.join([source, f'test_suite rule {family}', *(f'sh_test rule {label}' for label in numbered)])
        result = self.select(head, rows, tags=tags, members={family: numbered})
        self.assertEqual(numbered, result.stdout.splitlines())

    def test_the_macro_guard_keeps_a_shard_selected_by_a_changed_reader(self):
        package, name = 'family', 'fixture_test'
        family = f'//{package}:{name}'
        numbered = [f'{family}_shard_{index}' for index in (1, 2)]
        selector = assigned(selector_text(), 'RELATED_TESTS', repr({package: {name, name + '_shard_1', name + '_shard_2'}}))
        selector = assigned(selector, 'PATH_READERS', "{re.compile(r'^pkg/old$'): {'family': {'fixture_test_shard_1'}}}")
        self.write('.github/scripts/ci-required.py', selector)
        self.write(f'{package}/BUILD.bazel')
        self.write('pkg/macros.bzl')
        self.base = self.commit()
        self.write('pkg/macros.bzl', 'changed')
        guard_only = self.commit()
        self.write('pkg/old', 'changed')
        reader_changed = self.commit()
        sources = ['source file //pkg:BUILD.bazel', f'source file //{package}:BUILD.bazel']
        self.comparison('\n'.join([*sources, f'sh_test rule {family}', f'sh_test rule {numbered[1]}']))
        rows = '\n'.join([*sources, f'test_suite rule {family}', *(f'sh_test rule {label}' for label in numbered)])
        tags = {family: ['manual'], **{label: ['go-case-cap'] for label in numbered}}
        selected = self.select(reader_changed, rows, tags=tags, members={family: numbered}).stdout.splitlines()
        self.assertEqual(['//:gazelle_test', numbered[0]], selected)
        self.git('switch', '-q', '--detach', guard_only)
        selected = self.select(guard_only, rows, tags=tags, members={family: numbered}).stdout.splitlines()
        self.assertEqual(['//:gazelle_test'], selected)

    def test_a_related_family_name_selects_all_of_its_numbered_shards(self):
        grant, package = 'packages/envoy/natsgrant', 'packages/envoy/infra/gcp'
        family = f'//{package}:gcp_test'
        numbered = [f'{family}_shard_{index}' for index in (1, 2)]
        selector = selector_text().replace("'gcp_test', 'gcp_test_shard_2', 'gcp_test_shard_3', 'gcp_test_shard_4'",
                                           "'gcp_test'")
        self.write('.github/scripts/ci-required.py', selector)
        self.write(grant + '/BUILD.bazel')
        self.write(package + '/BUILD.bazel')
        self.write(grant + '/fixture')
        self.base = self.commit()
        self.write(grant + '/fixture', 'changed')
        head = self.commit()
        sources = [f'source file //{path}:BUILD.bazel' for path in (grant, package)]
        workspace = self.comparison('')
        rows = '\n'.join([
            *sources,
            f'test_suite rule {family}',
            *(f'sh_test rule {label}' for label in numbered),
            f'sh_test rule {family}_shard_3',
        ])
        tags = {family: ['manual'], **{label: ['go-case-cap'] for label in numbered}}
        self.results(rows, tags, path=workspace / 'results', members={family: numbered})
        result = self.select(head, rows, tags=tags, members={family: numbered})
        self.assertEqual([*numbered, '//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux'],
                         result.stdout.splitlines())

    def test_a_related_go_suite_cannot_lose_its_first_shard_after_migration(self):
        package = 'packages/envoy/infra/gcp'
        family = f'//{package}:gcp_test'
        numbered = [f'{family}_shard_{index}' for index in range(1, 5)]
        self.write(f'{package}/BUILD.bazel')
        self.write(f'{package}/fixture')
        self.base = self.commit()
        self.write(f'{package}/fixture', 'changed')
        head = self.commit()
        source = f'source file //{package}:BUILD.bazel'
        suite = f'test_suite rule {family}'
        leaves = [f'sh_test rule {label}' for label in numbered]
        tags = {family: ['manual'], **{label: ['go-case-cap'] for label in numbered}}
        workspace = self.comparison('')
        self.results('\n'.join([source, suite, *leaves]), tags, path=workspace / 'results',
                     members={family: numbered})
        for has_suite in (False, True):
            with self.subTest(has_suite=has_suite):
                rows = '\n'.join([source, *([suite] if has_suite else []), *leaves[1:]])
                members = {family: numbered[1:]} if has_suite else {}
                self.results(rows, tags, path='present', members=members)
                result = self.select(head, rows, fails=True, tags=tags, members=members)
                message = ('Required test is no longer small and nonmanual' if has_suite
                           else 'Removed or renamed a required test that the selector names')
                self.assertIn(f'{message}: {family}', result.stderr)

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

    def test_a_new_import_in_a_go_file_selects_the_check_of_the_module_files_and_an_edit_below_does_not(self):
        package = 'packages/envoy/infra/sub'
        path = package + '/rerank_test.go'
        source = ('package sub\n\nimport (\n\t"testing"\n\n\t"github.com/pulumi/pulumi/sdk/v3/go/pulumi"\n)\n\n'
                  'func TestBound(t *testing.T) {\n\tt.Log(\n\t\t"bound",\n\t)\n}\n')
        self.write(path, source)
        self.base = self.commit()
        self.write(path, source.replace('"bound"', '"example.com/bound"'))
        below = self.commit()
        self.git('checkout', '-q', '--detach', self.base)
        searchkit = '\t"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"\n'
        self.write(path, source.replace(')\n\nfunc', searchkit + ')\n\nfunc'))
        imported = self.commit()
        rows = f'source file //{package}:BUILD.bazel\n'
        self.comparison(rows)
        self.env['WORKSPACE_GUARD_SIZE'] = 'small'
        for head, check in ((below, []), (imported, ['//bazel/go:check_go_work_sum'])):
            with self.subTest(check=check):
                self.git('checkout', '-q', '--detach', head)
                self.assertEqual(['//:gazelle_test', *check, '//packages/envoy/infra:go_vet_darwin',
                                  '//packages/envoy/infra:go_vet_live'], self.select(head, rows).stdout.splitlines())

    def test_go_imports_change_with_a_file_or_a_package_from_outside_the_standard_library(self):
        changed = runpy.run_path(str(SCRIPT))['go_imports_changed']
        path, before = 'pkg/x.go', self.base
        for name, text, expected in (
            ('file added', 'package pkg\n', True),
            ('standard import added', 'package pkg\n\nimport "time"\n', False),
            ('import added', 'package pkg\n\nimport "time"\nimport clock "example.com/clock"\n', True),
            ('name of the import changed', 'package pkg\n\nimport (\n\t"time"\n\n\t"example.com/clock"\n)\n', False),
            ('file removed', None, True),
        ):
            with self.subTest(name), contextlib.chdir(self.root):
                if text is None:
                    Path(path).unlink()
                else:
                    self.write(path, text)
                after = self.commit()
                self.assertEqual(expected, changed(before, after))
                before = after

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

    def write_mutant(self):
        self.write(self.MUTATED + '/named.go', 'old\n')
        self.write(self.MUTATED + '/unnamed.go', 'old\n')
        self.write(self.MUTATED + '/checks/only_test.go')
        self.write(self.MUTATED + '/testdata/mutants/nats-one.patch', f'''# package: ./sub/checks/
# must fail: TestOne
--- a/{self.MUTATED}/named.go
+++ b/{self.MUTATED}/named.go
@@ -1 +1 @@
-old
+new
--- /dev/null
+++ b/{self.MUTATED}/created.go
@@ -0,0 +1 @@
+new
''')

    def test_what_the_mutant_patches_read_selects_every_part_of_their_apply_test(self):
        scripts = 'packages/envoy/scripts'
        self.write(scripts + '/BUILD.bazel')
        self.write_mutant()
        self.base = self.commit()
        cases = (
            ('a named file changed', {'named.go': 'changed\n'}, True, True),
            ('a named file deleted', {'named.go': None}, True, True),
            ('a named file renamed', {'named.go': None, 'renamed.go': 'old\n'}, True, True),
            ('a named file added', {'created.go': 'other\n'}, True, True),
            ('a patch changed', {'testdata/mutants/nats-one.patch': 'changed\n'}, True, False),
            ('a patch deleted', {'testdata/mutants/nats-one.patch': None}, True, True),
            ('a patch added', {'testdata/mutants/nats-two.patch': 'added\n'}, True, True),
            ('a named directory emptied', {'checks/only_test.go': None}, True, True),
            ('an unnamed file changed', {'unnamed.go': 'changed\n'}, False, True),
            ('an unnamed file deleted', {'unnamed.go': None}, False, True),
            ('a file of a named directory changed', {'checks/only_test.go': 'changed\n'}, False, True),
        )
        heads = []
        for _, files, _, _ in cases:
            self.git('checkout', '-q', '--detach', self.base)
            for name, data in files.items():
                if data is None:
                    (self.root / self.MUTATED / name).unlink()
                else:
                    self.write(f'{self.MUTATED}/{name}', data)
            heads.append(self.commit())
        parts = [f'//{scripts}:airlock_mutants_apply_part_{part}_test' for part in range(1, 6)]
        own = f'source file //{self.MUTATED}:BUILD.bazel\ngo_test rule //{self.MUTATED}:sub_test\n'
        related = f'source file //{scripts}:BUILD.bazel\nsh_test rule //{scripts}:other_test\n'
        related += ''.join(f'sh_test rule {label}\n' for label in parts)
        workspace = self.comparison('')
        for (change, _, selected, gazelle), head in zip(cases, heads):
            with self.subTest(change=change):
                self.git('checkout', '-q', '--detach', head)
                rows = own + related * selected
                self.results(rows, path=workspace / 'results')
                expected = parts * selected + ['//:gazelle_test'] * gazelle + [f'//{self.MUTATED}:sub_test']
                self.assertEqual(sorted(expected + self.ENVOY_VETS), self.select(head, rows).stdout.splitlines())
                self.assertEqual(selected, f'//{scripts}:*' in (self.root / 'query').read_text())
        self.git('checkout', '-q', '--detach', heads[0])
        self.assertEqual('', self.select(heads[0], f'source file //{self.MUTATED}:BUILD.bazel\n', mode=('larger',)).stdout)
        self.results(own + related, path=workspace / 'results')
        self.results(f'source file //{scripts}:BUILD.bazel\nsh_test rule {parts[4]}\n', path='present')
        rejected = self.select(heads[0], own + related, tags={parts[4]: ['manual']}, fails=True)
        self.assertIn('no longer small and nonmanual: ' + parts[4], rejected.stderr)

    def test_a_wildcard_selected_mutant_part_cannot_become_a_go_suite(self):
        scripts = 'packages/envoy/scripts'
        build = f'{scripts}/BUILD.bazel'
        family = f'//{scripts}:airlock_mutants_apply_part_5_test'
        sibling = f'//{scripts}:airlock_mutants_apply_part_4_test'
        members = [f'{family}_shard_{index}' for index in (1, 2)]
        self.write(build)
        self.write_mutant()
        self.base = self.commit()
        self.write(build, 'changed')
        self.write(self.MUTATED + '/testdata/mutants/nats-one.patch', 'changed')
        head = self.commit()
        common = (f'source file //{scripts}:BUILD.bazel\n'
                  f'source file //{self.MUTATED}:BUILD.bazel\n'
                  'source file //scripts:BUILD\n'
                  'sh_test rule //scripts:broker_role_inputs_test\n'
                  f'sh_test rule {sibling}\n')
        self.comparison(common + f'sh_test rule {family}')
        suite = f'test_suite rule {family}'
        self.results(f'source file //{scripts}:BUILD.bazel\n{suite}', path='present')
        rows = common + '\n'.join([suite, *(f'sh_test rule {member}' for member in members)])
        tags = {family: ['manual'], **{member: ['go-case-cap'] for member in members}}
        result = self.select(head, rows, fails=True, tags=tags, members={family: members})
        self.assertIn(f'Required test is no longer small and nonmanual: {family}', result.stderr)

    def test_a_named_file_changes_in_a_tree_without_the_apply_test(self):
        scripts = 'packages/envoy/scripts'
        self.write_mutant()
        workspace = None
        for package in (False, True):
            with self.subTest(package=package):
                if package:
                    self.git('worktree', 'remove', '--force', str(workspace))
                    self.write(scripts + '/BUILD.bazel')
                self.base = self.commit()
                self.write(self.MUTATED + '/named.go', f'changed {package}\n')
                head = self.commit()
                rows = f'source file //{self.MUTATED}:BUILD.bazel\ngo_test rule //{self.MUTATED}:sub_test\n'
                rows += f'source file //{scripts}:BUILD.bazel\nsh_test rule //{scripts}:other_test\n' * package
                workspace = self.comparison(rows)
                result = self.select(head, rows, fails=package)
                if package:
                    self.assertIn(f'Bazel lists no small nonmanual test at //{scripts}:airlock_mutants_apply*_test',
                                  result.stderr)
                else:
                    self.assertEqual(['//:gazelle_test', f'//{self.MUTATED}:sub_test', *self.ENVOY_VETS],
                                     result.stdout.splitlines())
                self.assertEqual(package, f'//{scripts}:*' in (self.root / 'query').read_text())


class ApiDocumentTest(RequiredFixture):
    contracts = 'packages/contracts'
    route = contracts + '/schemas/dispatch-openapi-v2/paths/%2Fapi%2Fv2%2Fissues.json'
    v1_route = contracts + '/schemas/dispatch-openapi/paths/%2Fapi%2Fv1%2Fissues.json'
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
        for package in (self.contracts, *self.packages):
            self.write(package + '/BUILD.bazel')
        self.write('packages/envoy-client/BUILD.bazel', f'sh_test(data = ["{self.documents}", "{self.generated}"])')
        self.write(self.route, '{"get": {"summary": "old"}, "post": {}}')
        self.write(self.v1_route, '{"get": {}}')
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
            f'sh_test rule {label}\n' for label in self.tests
            if label != without and label[2:].partition(':')[0] in packages)

    def change(self, path, text):
        self.git('checkout', '-q', '--detach', self.base)
        if text is None:
            (self.root / path).unlink()
        else:
            self.write(path, text)
        return self.commit()

    def selected(self, path, text, packages):
        rows = self.rows([self.contracts, *packages])
        self.results(rows, path=self.workspace / 'results')
        return self.select(self.change(path, text), rows).stdout.splitlines()

    def test_each_file_of_the_api_documents_selects_the_tests_that_read_them_whole(self):
        for path in ('schemas/dispatch-openapi/paths/new.json', 'schemas/dispatch-openapi-v2/components/new.json',
                     'schemas/dispatch-openapi-test-hooks/paths/new.json',
                     'schemas/dispatch-openapi-internal/paths/new.json', 'scripts/gen-api.ts',
                     'scripts/openapi-files.ts'):
            with self.subTest(path=path):
                self.assertEqual(sorted([*self.readers, self.schemas]),
                                 self.selected(f'{self.contracts}/{path}', '{}', self.packages))

    def test_another_file_of_the_contracts_selects_no_test_that_reads_the_documents(self):
        self.assertEqual([self.schemas],
                         self.selected(self.contracts + '/fixtures/new.json', '{}', ['packages/pi-legion']))

    def test_only_a_removed_route_selects_the_tests_that_use_single_routes(self):
        whole = sorted([*self.readers, self.schemas])
        every = sorted([*whole, self.checkout, *self.holders])
        for change, text, tests in (
            ('the path file is deleted', None, every),
            ('an operation is gone', '{"get": {"summary": "old"}}', every),
            ('an operation is added', '{"get": {"summary": "old"}, "post": {}, "put": {}}', whole),
            ('an operation is edited', '{"get": {"summary": "new"}, "post": {}}', whole),
        ):
            with self.subTest(change=change):
                self.assertEqual(tests, self.selected(self.route, text, self.packages))

    def test_a_path_file_that_leaves_the_v1_document_or_gets_a_new_name_is_a_removed_route(self):
        routes_removed = runpy.run_path(str(SCRIPT))['routes_removed']
        left = self.change(self.v1_route, None)
        self.git('checkout', '-q', '--detach', self.base)
        self.git('mv', self.route, self.route.replace('issues', 'tasks'))
        for change, head in (('left the /api/v1 document', left), ('got a new name', self.commit())):
            with self.subTest(change=change), contextlib.chdir(self.root):
                self.assertTrue(routes_removed(self.base, head))

    def test_the_packages_that_name_the_documents_are_those_of_the_head(self):
        before, after = '//packages/envoy-client:before_test', '//packages/pi-legion:after_test'
        self.write('rules.json', json.dumps({
            label: {'kind': 'sh_test', 'size': 'small', 'data': [self.generated]} for label in (before, after)}))
        self.write('packages/envoy-client/BUILD.bazel')
        self.write('packages/pi-legion/BUILD.bazel', f'sh_test(data = ["{self.documents}", "{self.generated}"])')
        self.assertEqual(sorted(['//:gazelle_test', *self.tests, after]),
                         self.selected(self.route, None, [*self.packages, 'packages/envoy-client']))

    def test_a_removed_route_that_no_test_would_notice_fails_selection(self):
        self.write('rules.json', '{}')
        rows = self.rows([self.contracts, *self.packages])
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
            ('M', f'{store}/testdata/older_migrations.txt', []),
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
        access = api + '/tests/access'
        names = [f'sight_walk_{part}_test' for part in range(1, 13)]
        parts = sorted(f'//{access}:{name}' for name in names)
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
        for path in (*probes, *(f'{package}/BUILD.bazel' for package in (*rules, access, issues))):
            self.write(path)
        census = {issues: [['go_test', 'issue_key_census_test', []]]}
        self.query_bazel(rules | census | {access: listed})
        self.base = self.commit()
        heads = {}
        for path in probes:
            self.git('checkout', '-q', '--detach', self.base)
            self.write(path, 'changed')
            heads[path] = self.commit()
        self.git('checkout', '-q', '--detach', self.base)
        self.query_bazel(rules | census | {access: [rule for rule in listed if rule[1] != names[6]]})
        lacks = self.commit()
        self.write(f'{api}/events.go', 'changed')
        lost = self.commit()
        workspace = self.comparison('')
        for path, expected in probes.items():
            with self.subTest(path=path):
                self.git('checkout', '-q', '--detach', heads[path])
                labels = self.select(heads[path]).stdout.splitlines()
                self.assertEqual(expected, [label for label in labels if label.startswith(f'//{access}:')])
                self.assertIn(f'//{packages[path]}:own_test', labels)
        self.git('checkout', '-q', '--detach', lost)
        for base, message in ((self.base, 'Removed or renamed a required test that the selector names: '),
                              (lacks, 'Bazel lists no small nonmanual test at ')):
            with self.subTest(part_missing=message):
                self.git('-C', str(workspace), 'checkout', '-q', '--detach', base)
                self.base = base
                self.assertIn(f'{message}//{access}:{names[6]}\n', self.select(lost, fails=True).stderr)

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


class StoreCheckTest(RequiredFixture):
    migrations = 'packages/daemon/internal/store/migrations'
    check = 'packages/daemon/cmd/legion-store-check'
    migration = migrations + '/20270101045242_outbox_first_reading.up.sql'
    vets = ['//packages/daemon:go_vet_darwin', '//packages/daemon:go_vet_e2e']

    def setUp(self):
        super().setUp()
        for package in (self.migrations, self.check):
            self.write(package + '/BUILD.bazel')
        self.write('bazel', QUERY_BAZEL)
        (self.root / 'bazel').chmod(0o755)

    def shards(self, count, name='legion-store-check_test'):
        numbered = (f'//{self.check}:{name}_shard_{number}' for number in range(2, count + 1))
        return [f'//{self.check}:{name}', *numbered]

    def rules(self, shards):
        return {self.migrations: [['go_test', 'migrations_test', []]],
                self.check: [['go_test', label.partition(':')[2], []] for label in shards] + [
                    ['go_test', 'legion-store-check_image_test', []]]}

    def selected(self, path, before, after, *, fails=False):
        self.write('bazel-rules.json', json.dumps(self.rules(before)))
        self.base = self.commit()
        self.write('bazel-rules.json', json.dumps(self.rules(after)))
        self.write(path, 'changed')
        head = self.commit()
        self.comparison('')
        return self.select(head, fails=fails)

    def test_only_a_change_of_the_daemon_store_or_its_migrations_selects_the_store_check(self):
        related = runpy.run_path(str(SCRIPT))['related_targets']
        check = {f'//{self.check}:legion-store-check_test'}
        for package, expected in (
            (self.migrations, check), ('packages/daemon/internal/store', check),
            ('packages/daemon/internal/store/noticelog', set()), ('packages/daemon/internal/record', set()),
            ('packages/envoy/internal/dispatch/store/migrations', set()),
        ):
            with self.subTest(package=package):
                self.assertEqual(expected, related({package}, {self.check: '100644'}, set(), False))

    def test_only_a_suffix_that_the_go_test_macro_gives_a_shard_names_one(self):
        public_test = runpy.run_path(str(SCRIPT))['public_test']
        for label, test in (('//p:t_shard_2', '//p:t'), ('//p:t_shard_10', '//p:t'), ('//p:t_shard_38', '//p:t'),
                            ('//p:t_shard_1', '//p:t_shard_1'), ('//p:t_shard_02', '//p:t_shard_02'),
                            ('//p:t_shard_', '//p:t_shard_'), ('//p:t', '//p:t')):
            with self.subTest(label=label):
                self.assertEqual(test, public_test(label))

    def test_a_new_migration_selects_each_shard_that_bazel_lists_at_the_head(self):
        result = self.selected(self.migration, self.shards(3), self.shards(4))
        self.assertEqual(sorted([*self.vets, f'//{self.migrations}:migrations_test', *self.shards(4)]),
                         result.stdout.splitlines())

    def test_a_migration_change_fails_when_the_store_check_is_gone(self):
        result = self.selected(self.migration, self.shards(3), self.shards(3, 'store_check_test'), fails=True)
        self.assertIn('Removed or renamed a required test that the selector names: '
                      f'//{self.check}:legion-store-check_test', result.stderr)

    def test_a_macro_change_compares_each_shard_of_the_store_check_and_runs_none(self):
        result = self.selected('pkg/macros.bzl', self.shards(3), self.shards(2))
        self.assertEqual(['//:gazelle_test'], result.stdout.splitlines())
        self.assertIn(f'Removed or renamed required test: //{self.check}:legion-store-check_test_shard_3\n',
                      result.stderr)
        for workspace in (self.root, self.root / 'base'):
            with self.subTest(workspace=workspace.name):
                queries = [json.loads(line)[-1] for line in (workspace / 'queries').read_text().splitlines()]
                small = [query for query in queries if 'attr(size, "^small$"' in query]
                self.assertTrue(small, queries)
                for query in small:
                    self.assertIn(f'//{self.check}:*', query)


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


class KeptGraphTest(RequiredFixture):
    """A selection makes the graph of its base from the kept graph of another commit, or has Bazel read all of it. The
    fake Bazel answers from the graph.json of the base: its targets, the files that the repositories read which a
    package loads, and, of a query of packages alone, the targets that the answer lacks and its exit status."""
    reader, other = '//packages/dispatch:reader_test', '//packages/dispatch:other_test'

    def setUp(self):
        super().setUp()
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.work = Path(work.name)
        self.cache = self.work / 'graph/graph.json'
        self.selector = runpy.run_path(str(SCRIPT))
        self.write('bazel', GRAPH_BAZEL)
        for path in ('packages/dispatch/BUILD.bazel', 'defs/BUILD.bazel', 'provider/before.txt', 'provider/after.txt',
                     'listed/a', 'listed/names', 'config/mode.txt'):
            self.write(path)
        self.write('provider/BUILD.bazel', 'load("//defs:choose.bzl", "choose")\nchoose(name = "chosen")\n')
        self.write('defs/choose.bzl', 'load("@listing//:chosen.bzl", "CHOSEN")\n')
        self.repositories = {'listing': ('provider', 'FILE:@@//listed/names 1\nDIRENTS:@@//listed 1\n')}

    def read(self, chosen, *, lost=(), status=0):
        """Commit a tree in which //provider:chosen reads this file, and give its graph to a selection: the tests that
        the graph selects for each changed file, and the queries that Bazel answered."""
        sources = {f'//{package}:BUILD.bazel': ('', []) for package in ('packages/dispatch', 'provider', 'defs')}
        self.write('graph.json', json.dumps({
            'targets': {**sources, '//defs:choose.bzl': ('', []), f'//provider:{chosen}': ('', []),
                        '//provider:chosen': ('filegroup', [f'//provider:{chosen}']),
                        self.reader: ('sh_test', ['//provider:chosen']), self.other: ('sh_test', [])},
            'repositories': self.repositories, 'lost': lost, 'status': status}))
        commit = self.commit()
        workspace = self.work / commit
        self.git('worktree', 'add', '-q', '--detach', str(workspace), commit)
        env = self.env | {'GITHUB_WORKSPACE': str(workspace), 'LEGION_TARGET_BAZEL': str(workspace / 'bazel'),
                          'LEGION_DISPATCH_GRAPH': str(self.cache)}
        with mock.patch.dict(os.environ, env), contextlib.chdir(self.root), contextlib.redirect_stderr(io.StringIO()):
            graph, _ = self.selector['dispatch_graph'](commit, update=True)
        return (lambda path: self.selector['dispatch_readers'](graph, {tuple(path.split('/'))}),
                Path(f'{workspace}.output/queries').read_text().split())

    def test_a_package_that_loads_what_a_rule_makes_of_a_directory_is_read_again(self):
        for name, quote in (('b', '"'), ('c', "'")):
            with self.subTest(quote=quote):
                self.cache.unlink(missing_ok=True)
                self.write('defs/choose.bzl', f'load({quote}@listing//:chosen.bzl{quote}, {quote}CHOSEN{quote})\n')
                self.write('listed/a', quote)
                self.assertEqual(['whole'], self.read('before.txt')[1])
                self.write(f'listed/{name}')
                selected, queries = self.read('after.txt')
                self.assertEqual((['packages'], {self.reader}), (queries, selected('provider/after.txt')))

    def test_a_file_that_a_newly_loaded_repository_read_selects_each_test(self):
        self.assertEqual(set(), self.read('before.txt')[0]('config/mode.txt'))
        self.write('provider/BUILD.bazel', 'load("@mode//:mode.bzl", "MODE")\n')
        self.repositories['mode'] = ('provider', 'FILE:@@//config/mode.txt 1\n')
        selected, queries = self.read('before.txt')
        self.assertEqual((['packages'], {self.reader, self.other}), (queries, selected('config/mode.txt')))

    def test_an_answer_that_lacks_a_target_leads_to_the_whole_graph(self):
        for lost in ('//provider:BUILD.bazel', '//provider:chosen'):
            with self.subTest(lost=lost):
                self.cache.unlink(missing_ok=True)
                self.write('listed/a', lost)
                self.read('before.txt')
                self.write('provider/BUILD.bazel', f'load("//defs:choose.bzl", "choose")\n# {lost}\n')
                selected, queries = self.read('after.txt', lost=[lost])
                self.assertEqual((['packages', 'whole'], {self.reader}), (queries, selected('provider/after.txt')))

    def test_a_damaged_graph_or_a_failed_query_leads_to_the_whole_graph(self):
        self.read('before.txt')
        kept = self.cache.read_text()
        edge = f'"//provider:chosen": ["{self.reader}"]'
        self.assertIn(edge, kept)
        for number, text in enumerate(('', '{}', kept.replace(edge, '"//provider:chosen": []'))):
            with self.subTest(text=text[:9], length=len(text)):
                self.cache.write_text(text)
                self.write('listed/a', str(number))
                selected, queries = self.read('before.txt')
                self.assertEqual((['whole'], {self.reader}), (queries, selected('provider/before.txt')))
        self.write('provider/BUILD.bazel', 'load("//defs:choose.bzl", "choose")\n')
        selected, queries = self.read('after.txt', status=7)
        self.assertEqual((['packages', 'whole'], {self.reader}), (queries, selected('provider/after.txt')))
