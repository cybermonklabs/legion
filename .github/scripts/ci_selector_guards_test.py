import ast
import contextlib
import io
import json
import os
from pathlib import Path
import runpy
import re
import subprocess
import sys
import tempfile
import unittest
from unittest import mock


SCRIPT = Path(__file__).absolute().with_name('ci-required.py')
# Bazel's answer to the query of the whole graph that a larger selection makes (dependent_packages), for the checkout in
# the working directory: the BUILD file of each package of HEAD, and rules that read only their own package's files, so
# that no package depends on another. rules holds [kind, name, tags] or [kind, name, tags, size] rows of some packages;
# each other package has one filegroup.
WHOLE_GRAPH = r'''
def whole_graph(rules):
    import json
    import subprocess
    import sys
    tree = subprocess.check_output(['git', 'ls-tree', '-rz', '--full-tree', '--name-only', 'HEAD'], text=True)
    paths = tree.split('\0')[:-1]
    builds = {path.rpartition('/')[0]: path.rpartition('/')[2] for path in paths
              if path.rpartition('/')[2] in ('BUILD', 'BUILD.bazel')}
    files = {}
    for path in paths:
        parents, directory = [], path
        while directory:
            directory = directory.rpartition('/')[0]
            parents.append(directory)
        package = next((parent for parent in parents if parent in builds), None)
        if package is not None and path != (f'{package}/' if package else '') + builds[package]:
            files.setdefault(package, []).append(f'//{package}:{path.removeprefix(package + "/") if package else path}')
    inputs = '--noproto:rule_inputs_and_outputs' not in sys.argv
    for package, build in sorted(builds.items()):
        print(json.dumps({'type': 'SOURCE_FILE', 'sourceFile': {'name': f'//{package}:{build}'}}))
        for kind, name, *_ in rules.get(package, [['filegroup', 'srcs', []]]):
            rule = {'name': f'//{package}:{name}', 'ruleClass': kind}
            if inputs and files.get(package):
                rule['ruleInput'] = files[package]
            print(json.dumps({'type': 'RULE', 'rule': rule}))
'''
QUERY_BAZEL = '#!' + sys.executable + r'''
import json
import re
import sys
from pathlib import Path
''' + WHOLE_GRAPH + r'''
rules = json.loads(Path(__file__).with_name('bazel-rules.fixture').read_text())
if sys.argv[-1].startswith('//... '):
    sys.exit(whole_graph(rules))
Path('query').write_text('\n'.join(sys.argv[1:]) + '\n')
with Path('queries').open('a') as log:
    log.write(json.dumps(sys.argv[1:]) + '\n')
pool = set(re.search(r'set\(([^)]*)\)', sys.argv[-1])[1].split())
sizes = re.search(r'attr\(size, "([^"]*)"', sys.argv[-1])
packages = {label.removeprefix('//').removesuffix(':*') for label in pool if label.endswith(':*')}
for package in sorted(packages):
    print(json.dumps({'type': 'SOURCE_FILE', 'sourceFile': {'name': f'//{package}:BUILD.bazel'}}))
for package, targets in rules.items():
    for kind, name, tags, *size in targets:
        label = f'//{package}:{name}'
        if (package not in packages and label not in pool) or size and sizes and not re.search(sizes[1], size[0]):
            continue
        print(json.dumps({'type': 'RULE', 'rule': {'name': label, 'ruleClass': kind,
                                                   'attribute': [{'name': 'tags', 'stringListValue': tags}]}}))
for label, name, sizes in (('//:gazelle_test', 'gazelle', 'attr(size, "^small$"'),
                           ('//packages/envoy/internal/dispatch/architecture/notes:notes_front_matter_test', 'notes',
                            'attr(size,')):
    found = Path(__file__).with_name(name)
    if label in pool and sizes in sys.argv[-1] and found.is_file() and found.read_text().strip():
        print(found.read_text().strip())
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
# As Bazel's query does, a pattern fails where its package has no BUILD file, and a label where its package has no such
# target.
for word in ' '.join(re.findall(r'set\(([^)]*)\)', query)).split():
    package, _, name = word[2:].partition(':')
    if not any(Path(package, build).is_file() for build in ('BUILD', 'BUILD.bazel')):
        sys.exit(f"ERROR: no such package '{package}': BUILD file not found")
    if name != '*' and word not in graph['targets']:
        sys.exit(f"ERROR: no such target '{word}'")
for name, (loader, marker) in graph['repositories'].items():
    if packages is None or loader in packages:
        (output / f'external/@+_repo_rules+{name}.marker').write_text(marker)
# As Bazel's query does, the whole graph holds a test of a larger size only where the query names it outside its filter of
# small tests.
small = query.partition('attr(size, "^small$",')[2].partition('))')[0]
for label, (kind, inputs, *size) in graph['targets'].items():
    size = size[0] if size else 'small'
    if packages is None and size != 'small' and label not in query.replace(small, ''):
        continue
    if packages is None or label[2:].partition(':')[0] in packages and label not in graph['lost']:
        rule = {'name': label, 'ruleClass': kind, 'ruleInput': inputs, 'attribute': [{'name': 'size', 'stringValue': size}]}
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
        tools = tempfile.TemporaryDirectory()
        self.addCleanup(tools.cleanup)
        graph = Path(tools.name, 'whole-graph')
        graph.write_text('#!' + sys.executable + '\n' + WHOLE_GRAPH + '\nwhole_graph({})\n')
        graph.chmod(0o755)
        self.env = dict(os.environ, GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull,
                        BAZEL=str(self.root / 'bazel'), WHOLE_GRAPH_BAZEL=str(graph))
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
    *'//... union '*) exec "$WHOLE_GRAPH_BAZEL" "$@" ;;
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
    *'kind(".* rule$", $pool)'*)
        rules=results
        if [ -f present ]; then rules=present; fi
        QUERY="$*" awk 'match($0, /"name": "[^":]*:/) && index(ENVIRON["QUERY"], substr($0, RSTART + 9, RLENGTH - 9) "*")' "$rules"
        ;;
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


class BiomeSelectionTest(RequiredFixture):
    def test_a_docs_only_change_requires_all_five_biome_parts(self):
        self.write('.github/scripts/ci-required.py', selector_text(always_required=True))
        self.base = self.commit()
        self.write('docs/biome-control.md')
        head = self.commit()
        rows = 'source file //:BUILD.bazel\n'
        self.comparison(rows)
        actual = self.select(head, rows).stdout.splitlines()
        self.assertEqual([
            '//scripts:check_biome_tree_daemon',
            '//scripts:check_biome_tree_dispatch_server',
            '//scripts:check_biome_tree_dispatch_web',
            '//scripts:check_biome_tree_envoy',
            '//scripts:check_biome_tree_rest',
        ], [label for label in actual if label.startswith('//scripts:check_biome_tree_')])

    def test_the_selector_rejects_a_tree_as_its_comparison_base(self):
        head = self.base
        self.base = self.git('rev-parse', 'HEAD^{tree}')
        result = self.select(head, fails=True)
        self.assertIn('The comparison base is not a commit', result.stderr)


class RequiredTest(RequiredFixture):
    MUTATED = 'packages/envoy/sub'
    ENVOY_VETS = ['//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux']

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
                    self.assertEqual(selects, 'proof_selection_test' in inputs(base, head)[-2])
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

    def test_shared_model_config_selects_fence_and_rejects_fence_demotion(self):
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
        compared = [f'//{lean}:{name}' for name in ('modules_test', 'step_agentsession_fixed_seed_test', 'step_agentsession_test')]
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
        lean, tools = step + '/lean', 'packages/daemon/internal/core/lean'
        compared = {f'//{lean}:{name}' for name in ('modules_test', 'step_agentsession_fixed_seed_test', 'step_agentsession_test')}
        for package, expected in (
            (step, compared), (lean, compared), (step + '/leancopy', compared), (tools, compared),
            (tools + '/leancores', compared), (tools + '/leancodec', compared), (tools + '/leanlink', compared),
            (step + '-old', set()), ('packages/daemon/internal/core', set()),
            ('packages/daemon/internal/agentsession/driver', set()),
        ):
            with self.subTest(package=package):
                self.assertEqual(expected, related({package}, {lean: '100644'}, set(), False))

    def test_a_change_of_the_task_graph_selects_its_lean_comparison_and_rejects_its_demotion(self):
        graph = 'packages/daemon/internal/core/taskgraph'
        lean = graph + '/lean'
        for package in (graph, lean):
            self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write(graph + '/decide.go')
        head = self.commit()
        compared = [f'//{lean}:modules_test', f'//{lean}:step_taskgraph_test']
        rows = ''.join(f'source file //{package}:BUILD.bazel\n' for package in (graph, lean))
        rows += ''.join(f'sh_test rule {label}\n' for label in compared)
        self.comparison(rows)
        self.assertEqual(sorted(['//:gazelle_test', '//packages/daemon:go_vet_darwin', '//packages/daemon:go_vet_e2e', *compared]),
                         self.select(head, rows).stdout.splitlines())
        self.results(''.join(row + '\n' for row in rows.splitlines() if f'//{lean}:' in row), path='present')
        for label in compared:
            with self.subTest(label=label):
                result = self.select(head, rows, tags={label: ['manual']}, fails=True)
                self.assertIn('no longer small and nonmanual: ' + label, result.stderr)

    def test_the_lean_comparison_of_the_task_graph_follows_the_code_it_shares(self):
        related = runpy.run_path(str(SCRIPT))['related_targets']
        graph = 'packages/daemon/internal/core/taskgraph'
        step = 'packages/daemon/internal/core/agentsession'
        lean, tools = graph + '/lean', 'packages/daemon/internal/core/lean'
        compared = {f'//{lean}:modules_test', f'//{lean}:step_taskgraph_test'}
        for package, expected in (
            (graph, compared), (lean, compared), (graph + '/leancopy', compared), (tools, compared),
            (tools + '/leancores', compared), (tools + '/leancodec', compared), (tools + '/leanlink', compared),
            (step, set()), (step + '/lean', set()), (graph + '-old', set()), ('packages/daemon/internal/core', set()),
        ):
            with self.subTest(package=package):
                self.assertEqual(expected, related({package}, {lean: '100644'}, set(), False))

    def test_the_lock_classes_follow_the_daemon_and_the_model(self):
        related = runpy.run_path(str(SCRIPT))['related_targets']
        classes = 'packages/daemon/internal/platform/pg/lockorder'
        selected = {f'//{classes}:lockorder_test'}
        for package, expected in (
            ('packages/daemon', selected), ('packages/daemon/internal/admit', selected), ('packages/daemon/cmd/legiond', selected),
            ('tests/models', selected), ('packages/envoy/internal/store', set()),
        ):
            with self.subTest(package=package):
                self.assertEqual(expected, related({package}, {classes: '100644'}, set(), False))

    def test_a_change_of_the_server_selects_the_dead_code_and_import_checks(self):
        server = 'packages/envoy/cmd/dispatch'
        dead_code = 'packages/envoy/checks/dead-code'
        order = 'packages/envoy/checks/subject-order'
        kinds = 'packages/envoy/checks/graph-kinds'
        marks = 'packages/envoy/checks/marks'
        for package in (server, dead_code, order, kinds, marks):
            self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write(server + '/main.go')
        head = self.commit()
        tests = [f'//{dead_code}:deadcode_test', f'//{dead_code}:unused_test', f'//{kinds}:graph-kinds_test',
                 f'//{marks}:marks_test', f'//{order}:subject_order_test']
        added = f'//{order}:a_run_that_the_base_lacks_test'
        rows = ''.join(f'source file //{package}:BUILD.bazel\n' for package in (server, dead_code, order, kinds, marks))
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
            ('packages/envoy/dispatchops', server), ('packages/envoy/dispatchops/priorities', server),
            ('packages/envoy/infra', set()), ('packages/envoy/infra/gcp', set()), ('packages/envoy-client', set()),
        ):
            with self.subTest(changed=changed):
                self.assertEqual(expected, selector['related_targets']({changed}, definitions, set(), False))
                self.assertEqual(bool(expected), selector['changes_envoy_module']({changed}))
        order = {'packages/envoy/checks/subject-order'}
        self.assertEqual(set(), selector['related_targets'](order, definitions, set(), False))
        self.assertTrue(selector['changes_envoy_module'](order))

    def test_a_change_of_a_release_list_selects_the_import_check(self):
        order = 'packages/envoy/checks/subject-order'
        for package in ('packages/envoy/checks/dead-code', order, 'docs/site'):
            self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write('.github/go-release-targets.json')
        head = self.commit()
        check = f'//{order}:subject_order_test'
        rows = f'source file //:BUILD.bazel\nsource file //{order}:BUILD.bazel\nsh_test rule {check}\n'
        self.comparison(rows)
        self.assertEqual([check], self.select(head, rows).stdout.splitlines())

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

    def test_a_change_in_a_package_selects_the_type_checks_that_the_list_names_for_it(self):
        readers = {'tree/lib': ['//reader/one:typecheck', '//reader/two:typecheck_e2e',
                                '//reader/three:typecheck_large', '//reader/gone:typecheck'],
                   'tree/other': ['//reader/one:typecheck_other']}
        self.write('.github/typecheck-readers.json', json.dumps(readers))
        for package in ('tree/lib', 'tree/lib/nested', 'tree/library', 'reader/one', 'reader/two', 'reader/three'):
            self.write(package + '/BUILD.bazel')
            self.write(package + '/notes.txt')
        self.write('bazel', QUERY_BAZEL)
        (self.root / 'bazel').chmod(0o755)
        self.write('bazel-rules.fixture', json.dumps({
            'reader/one': [['sh_test', name, [], 'small'] for name in ('typecheck', 'typecheck_other', 'unit')],
            'reader/two': [['sh_test', 'typecheck_e2e', [], 'medium']],
            'reader/three': [['sh_test', 'typecheck_large', [], 'large']]}))
        self.base = self.commit()
        heads = {}
        for package in ('tree/lib', 'tree/lib/nested', 'tree/library'):
            self.git('checkout', '-q', '--detach', self.base)
            self.write(package + '/notes.txt', 'changed')
            heads[package] = self.commit()
        self.comparison('')
        small, medium = ['//reader/one:typecheck'], ['//reader/two:typecheck_e2e']
        larger = ['//reader/three:typecheck_large', '//reader/two:typecheck_e2e']
        for package, selects in (('tree/lib', True), ('tree/lib/nested', False), ('tree/library', False)):
            for mode, expected in (('required', small), ('larger', larger), ('medium', medium)):
                with self.subTest(package=package, mode=mode):
                    self.git('checkout', '-q', '--detach', heads[package])
                    result = self.select(heads[package], mode=() if mode == 'required' else (mode,))
                    self.assertEqual(expected if selects else [], result.stdout.splitlines())
                    query = (self.root / 'query').read_text()
                    self.assertEqual(selects, '//reader/two:*' in query)
                    self.assertNotIn('//reader/gone:*', query)

    def test_a_change_in_a_package_selects_the_type_checks_that_the_tested_list_adds(self):
        self.write('.github/typecheck-readers.json', json.dumps({'tree/lib': ['//reader/one:typecheck']}))
        for package in ('tree/lib', 'reader/one', 'reader/two'):
            self.write(package + '/BUILD.bazel')
        self.write('tree/lib/notes.txt')
        self.write('bazel', QUERY_BAZEL)
        (self.root / 'bazel').chmod(0o755)
        self.write('bazel-rules.fixture', json.dumps({
            'reader/one': [['sh_test', 'typecheck', []]],
            'reader/two': [['sh_test', 'typecheck', []], ['sh_test', 'checks/typecheck', []]],
            'scripts': [['sh_test', 'typecheck_readers_test', []]]}))
        self.base = self.commit()
        lists = {'added': '{"tree/lib": ["//reader/one:typecheck", "//reader/two:typecheck"]}',
                 'slash': '{"tree/lib": ["//reader/one:typecheck", "//reader/two:checks/typecheck"]}',
                 'dropped': '{"tree/lib": []}', 'query': '{"tree/lib": ["//reader/two:typecheck except //..."]}',
                 'dots': '{"tree/lib": ["//...:typecheck"]}', 'string': '{"tree/lib": "//reader/two:typecheck"}',
                 'text': 'not JSON'}
        heads = {}
        for name, text in lists.items():
            self.git('checkout', '-q', '--detach', self.base)
            self.write('tree/lib/notes.txt', 'changed')
            self.write('.github/typecheck-readers.json', text)
            heads[name] = self.commit()
        self.comparison('')
        readers = '//scripts:typecheck_readers_test'
        for name, expected in (('added', ['//reader/one:typecheck', '//reader/two:typecheck', readers]),
                               ('slash', ['//reader/one:typecheck', '//reader/two:checks/typecheck', readers]),
                               ('dropped', ['//reader/one:typecheck', readers])):
            with self.subTest(name=name):
                self.git('checkout', '-q', '--detach', heads[name])
                self.assertEqual(expected, self.select(heads[name]).stdout.splitlines())
        for name in ('query', 'dots', 'string', 'text'):
            with self.subTest(name=name):
                self.git('checkout', '-q', '--detach', heads[name])
                result = self.select(heads[name], fails=True)
                self.assertIn('.github/typecheck-readers.json of the tested commit', result.stderr)

    def test_a_macro_change_may_not_demote_a_type_check_of_the_list(self):
        self.write('.github/typecheck-readers.json', json.dumps({'tree/lib': ['//reader/one:typecheck']}))
        for package in ('tree/lib', 'reader/one', 'reader/two'):
            self.write(package + '/BUILD.bazel')
        self.write('pkg/macros.bzl')
        self.write('bazel', QUERY_BAZEL)
        (self.root / 'bazel').chmod(0o755)
        scripts = [['sh_test', 'typecheck_readers_test', []]]
        other = [['sh_test', 'typecheck', []]]
        self.write('bazel-rules.fixture', json.dumps({'reader/one': [['sh_test', 'typecheck', []]], 'reader/two': other,
                                                   'scripts': scripts}))
        self.base = self.commit()
        heads = {}
        for name, rules, listed in (('kept', [['sh_test', 'typecheck', []]], ['//reader/one:typecheck']),
                                    ('demoted', [['sh_test', 'typecheck', ['manual']]], ['//reader/one:typecheck']),
                                    ('removed', [['sh_test', 'unit', []]], ['//reader/one:typecheck']),
                                    ('renamed', [['sh_test', 'tsc', []]], ['//reader/one:tsc']),
                                    ('added', [['sh_test', 'typecheck', []]],
                                     ['//reader/one:typecheck', '//reader/two:typecheck'])):
            self.git('checkout', '-q', '--detach', self.base)
            self.write('bazel-rules.fixture', json.dumps({'reader/one': rules, 'reader/two': other, 'scripts': scripts}))
            self.write('.github/typecheck-readers.json', json.dumps({'tree/lib': listed}))
            self.write('pkg/macros.bzl', 'changed')
            heads[name] = self.commit()
        self.comparison('')
        for name in ('kept', 'renamed', 'added'):
            with self.subTest(name=name):
                self.git('checkout', '-q', '--detach', heads[name])
                self.assertEqual(['//:gazelle_test', '//scripts:typecheck_readers_test'],
                                 self.select(heads[name]).stdout.splitlines())
        listed = 'Removed or renamed a required test that .github/typecheck-readers.json names'
        for name, refusal in (('demoted', 'Required test is no longer small and nonmanual'), ('removed', listed)):
            with self.subTest(name=name):
                self.git('checkout', '-q', '--detach', heads[name])
                result = self.select(heads[name], fails=True)
                self.assertIn(f'{refusal}: //reader/one:typecheck\n', result.stderr)

    def test_a_base_whose_list_is_empty_takes_the_readers_that_the_tested_list_adds(self):
        lists = runpy.run_path(str(SCRIPT))['typecheck_lists']
        self.write('.github/typecheck-readers.json', '{}')
        base = self.commit()
        self.write('.github/typecheck-readers.json', json.dumps({'tree/lib': ['//reader/one:typecheck']}))
        head = self.commit()
        (self.root / '.github/typecheck-readers.json').unlink()
        bare = self.commit()
        added = {'tree/lib': {'//reader/one:typecheck'}}
        with contextlib.chdir(self.root):
            self.assertEqual(({}, added, added), lists(base, head))
            self.assertEqual(({}, {}, {}), lists(bare, head))

    def test_a_change_that_can_move_a_compiled_file_selects_the_check_of_the_list(self):
        cases = (
            ('packages/one/src/a.ts', True), ('packages/one/src/a.tsx', True), ('packages/one/src/a.mts', True),
            ('packages/one/src/a.js', True), ('packages/one/src/a.mjs', True),
            ('packages/one/tsconfig.json', True), ('packages/one/tsconfig.app.json', True),
            ('packages/one/compiler-options.json', True), ('packages/one/compiler.jsonc', True),
            ('packages/one/package.json', True),
            ('packages/one/BUILD.bazel', True), ('packages/one/macros.bzl', True), ('bun.lock', True),
            ('.github/typecheck-readers.json', True), ('scripts/typecheck-readers.ts', True),
            ('packages/one/README.md', False), ('packages/one/main.go', False), ('packages/one/notes.txt', False),
            ('packages/one/src/bun.lock', False),
        )
        inputs = runpy.run_path(str(SCRIPT))['changed_inputs']
        self.write('packages/one/BUILD.bazel')
        for path, _ in cases:
            self.write(path)
        self.write('.github/typecheck-readers.json', 'not JSON')
        base = self.commit()
        with contextlib.chdir(self.root):
            for path, selects in cases:
                with self.subTest(path=path):
                    self.write(path, '{"packages/one": []}' if path.endswith('readers.json') else 'changed')
                    head = self.commit()
                    self.assertEqual(selects, 'typecheck_readers_test' in inputs(base, head)[-2])
                    base = head
            (self.root / '.github/typecheck-readers.json').unlink()
            base = self.commit()
            self.write('packages/one/src/a.ts', 'changed again')
            self.assertNotIn('typecheck_readers_test', inputs(base, self.commit())[-2])

    def test_a_macro_change_keeps_a_check_that_another_rule_selects_and_the_tested_list_names(self):
        kinds = 'packages/envoy/checks/graph-kinds'
        check = f'//{kinds}:graph-kinds_test'
        self.write('.github/typecheck-readers.json', json.dumps({'tree/lib': ['//reader/one:typecheck']}))
        for package in ('tree/lib', 'reader/one', kinds):
            self.write(package + '/BUILD.bazel')
        self.write('pkg/macros.bzl')
        self.write('packages/envoy/sub/notes.txt')
        self.write('bazel', QUERY_BAZEL)
        (self.root / 'bazel').chmod(0o755)
        self.write('bazel-rules.fixture', json.dumps({
            'reader/one': [['sh_test', 'typecheck', []]], kinds: [['sh_test', 'graph-kinds_test', []]],
            'packages/envoy/sub': [['sh_test', 'unit', []]],
            'scripts': [['sh_test', 'typecheck_readers_test', []]]}))
        self.base = self.commit()
        self.write('pkg/macros.bzl', 'changed')
        self.write('packages/envoy/sub/notes.txt', 'changed')
        self.write('.github/typecheck-readers.json', json.dumps({'tree/lib': ['//reader/one:typecheck', check]}))
        head = self.commit()
        self.comparison('')
        selected = self.select(head).stdout.splitlines()
        self.assertIn(check, selected)
        self.assertIn('//packages/envoy/sub:unit', selected)
        self.assertNotIn('//reader/one:typecheck', selected)

    def test_a_macro_change_keeps_a_test_that_the_change_adds_and_the_tested_list_names(self):
        self.write('.github/typecheck-readers.json', json.dumps({'tree/lib': ['//reader/one:typecheck',
                                                                             '//:gazelle_test']}))
        for package in ('tree/lib', 'reader/one'):
            self.write(package + '/BUILD.bazel')
        self.write('pkg/macros.bzl')
        self.write('bazel', QUERY_BAZEL)
        (self.root / 'bazel').chmod(0o755)
        self.write('bazel-rules.fixture', json.dumps({
            '': [['sh_test', 'gazelle_test', []]], 'reader/one': [['sh_test', 'typecheck', []]],
            'pkg': [['sh_test', 'unit', []]], 'scripts': [['sh_test', 'typecheck_readers_test', []]]}))
        self.base = self.commit()
        self.write('pkg/macros.bzl', 'changed')
        self.write('pkg/BUILD.bazel', 'changed')
        head = self.commit()
        self.comparison('')
        selected = self.select(head).stdout.splitlines()
        self.assertIn('//:gazelle_test', selected)
        self.assertNotIn('//reader/one:typecheck', selected)

    def test_a_macro_change_may_not_demote_a_listed_type_check_that_fails_on_main(self):
        self.write_selector(known_failures=('//reader/one:typecheck',))
        self.write('.github/typecheck-readers.json', json.dumps({'tree/lib': ['//reader/one:typecheck']}))
        for package in ('tree/lib', 'reader/one'):
            self.write(package + '/BUILD.bazel')
        self.write('pkg/macros.bzl')
        self.write('bazel', QUERY_BAZEL)
        (self.root / 'bazel').chmod(0o755)
        scripts = [['sh_test', 'typecheck_readers_test', []]]
        self.write('bazel-rules.fixture', json.dumps({'reader/one': [['sh_test', 'typecheck', []]], 'scripts': scripts}))
        self.base = self.commit()
        self.write('bazel-rules.fixture', json.dumps({'reader/one': [['sh_test', 'typecheck', ['manual']]],
                                                   'scripts': scripts}))
        self.write('pkg/macros.bzl', 'changed')
        head = self.commit()
        self.comparison('')
        result = self.select(head, fails=True)
        self.assertIn('Required test is no longer small and nonmanual: //reader/one:typecheck\n', result.stderr)

    def test_a_type_check_of_the_list_of_any_size_may_not_become_manual(self):
        self.write('.github/typecheck-readers.json', json.dumps({'tree/lib': ['//reader/two:typecheck_e2e']}))
        for package in ('tree/lib', 'reader/two'):
            self.write(package + '/BUILD.bazel')
        self.write('bazel', QUERY_BAZEL)
        (self.root / 'bazel').chmod(0o755)
        scripts = [['sh_test', 'typecheck_readers_test', []]]
        rules = {'reader/two': [['sh_test', 'typecheck_e2e', [], 'medium'], ['sh_test', 'held', ['manual']]],
                 'scripts': scripts}
        self.write('bazel-rules.fixture', json.dumps(rules))
        self.base = self.commit()
        heads = {}
        for name, tags in (('kept', []), ('manual', ['manual'])):
            self.git('checkout', '-q', '--detach', self.base)
            rules['reader/two'][0][2] = tags
            self.write('bazel-rules.fixture', json.dumps(rules))
            self.write('reader/two/BUILD.bazel', 'changed')
            heads[name] = self.commit()
        self.git('checkout', '-q', '--detach', self.base)
        self.write('.github/typecheck-readers.json', json.dumps({'tree/lib': ['//reader/two:typecheck_e2e',
                                                                             '//reader/two:held']}))
        heads['listed'] = self.commit()
        self.comparison('')
        self.git('checkout', '-q', '--detach', heads['kept'])
        self.assertNotIn('typecheck_e2e', self.select(heads['kept']).stdout)
        for name, label in (('manual', 'typecheck_e2e'), ('listed', 'held')):
            with self.subTest(name=name):
                self.git('checkout', '-q', '--detach', heads[name])
                result = self.select(heads[name], fails=True)
                self.assertIn('.github/typecheck-readers.json names a type check that is no nonmanual test rule: '
                              f'//reader/two:{label}\n', result.stderr)

    def test_a_file_of_scripts_e2e_selects_the_check_one_package_below_that_reads_it(self):
        self.write('.git/info/exclude', '/base\n/query\n/results\n')
        self.write('scripts/e2e/lib/BUILD.bazel')
        for name in ('program.ts', 'program.sh', 'testdata/program.ts', 'testdata/program.sh'):
            self.write('scripts/e2e/' + name)
        self.base = self.commit()
        own = 'source file //scripts:BUILD\nsh_test rule //scripts:bun_test\n'
        compiled = own + 'source file //scripts/e2e/lib:BUILD.bazel\n'
        compiled += ''.join(f'sh_test rule //scripts/e2e/lib:{name}\n'
                            for name in ('bun_test', 'bun_test_start_settings_checkout', 'typecheck'))
        scan = ['//scripts/e2e/lib:bun_test_start_settings_checkout']
        workspace = self.comparison('')
        for name, text, rows, checks in (
            ('program.ts', 'changed', compiled, ['//scripts/e2e/lib:typecheck']),
            ('program.ts', None, compiled, ['//scripts/e2e/lib:typecheck']),
            ('added.ts', 'new', compiled, ['//scripts/e2e/lib:typecheck']),
            ('program.sh', 'changed', compiled, scan),
            ('program.sh', None, compiled, scan),
            ('added.sh', 'new', compiled, scan),
            ('testdata/program.sh', 'changed', compiled, scan),
            ('testdata/program.ts', 'changed', own, []),
        ):
            with self.subTest(name=name, text=text):
                self.git('checkout', '-q', '--detach', self.base)
                if text is None:
                    (self.root / 'scripts/e2e' / name).unlink()
                else:
                    self.write('scripts/e2e/' + name, text)
                self.results(rows, path=workspace / 'results')
                self.assertEqual(sorted([*checks, '//scripts:bun_test']),
                                 self.select(self.commit(), rows).stdout.splitlines())

    def test_a_change_of_an_api_handler_selects_the_two_tests_that_render_the_documents_from_it(self):
        handlers = 'packages/envoy/internal/dispatch/api/checks'
        census, server = 'packages/envoy/internal/dispatch/api/tests/issues', 'packages/envoy/cmd/dispatch'
        for package in (handlers, census, server, 'packages/envoy/cmd/merge-bot-check', 'packages/pi-legion',
                        'scripts/search-measure'):
            self.write(package + '/BUILD.bazel')
        self.write(handlers + '/route.go')
        self.base = self.commit()
        self.write(handlers + '/route.go', 'changed')
        head = self.commit()
        rows = ''.join(f'source file //{package}:BUILD.bazel\n' for package in (handlers, census, server))
        rows += f'go_test rule //{census}:issue_key_census_test\n'
        rendered = [f'//{server}:openapi_check', f'//{server}:openapi_hooks_check']
        rows += ''.join(f'sh_test rule {label}\n' for label in (*rendered, f'//{server}:other_test'))
        self.comparison(rows)
        self.assertEqual(['//:gazelle_test', *rendered, f'//{census}:issue_key_census_test',
                          '//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux'],
                         self.select(head, rows).stdout.splitlines())

    def test_a_change_of_the_statements_selects_the_tests_that_compare_them(self):
        related = runpy.run_path(str(SCRIPT))['related_targets']
        dispatch = 'packages/envoy/internal/dispatch'
        names = {f'//{dispatch}/blockwire:blockwire_test', f'//{dispatch}/graphstore:graphstore_kinds_test',
                 f'//{dispatch}/store:store_table_classes_test', f'//{dispatch}/store/storetest:storetest_kinds_test',
                 f'//{dispatch}/toolspec:toolspec_test'}
        definitions = {label[2:].partition(':')[0]: '100644' for label in names}
        for package, expected in (
            ('statements', names), ('statements/kindstest', names), ('statements-old', set()), ('store', set()), ('toolspec', set()),
        ):
            with self.subTest(package=package):
                self.assertEqual(expected, related({f'{dispatch}/{package}'}, definitions, set(), False))

    def test_what_the_server_renders_the_documents_from_selects_the_two_tests_that_compare_them(self):
        readers = runpy.run_path(str(SCRIPT))['PATH_READERS']
        api = 'packages/envoy/internal/dispatch/api'
        rendered = {'packages/envoy/cmd/dispatch': {'openapi_check', 'openapi_hooks_check'}}
        for path, expected in (
            (api + '/routes_release.go', True), (api + '/core/requestkit/body.go', True),
            (api + '/tests/access/hidden.go', True), ('packages/envoy/go.mod', True),
            (api + '/core/body_test.go', False), (api + '/testdata/rows.txt', False), (api + '/BUILD.bazel', False),
            ('packages/envoy/internal/dispatch/apicode/code.go', False), ('packages/envoy/go.sum', False),
            ('packages/envoy/cmd/listener/main.go', False), ('packages/daemon/go.mod', False),
        ):
            with self.subTest(path=path):
                self.assertEqual([rendered] * expected,
                                 [tests for pattern, tests in readers.items()
                                  if rendered.keys() & tests.keys() and pattern.fullmatch(path)])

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

    def test_a_file_that_a_fault_patch_names_selects_the_control_of_that_patch(self):
        rules, route = 'packages/envoy/internal/copyrules', 'packages/envoy/internal/fanout/route'
        model = 'packages/envoy/internal/dispatch/legion/fencemodel'
        for name in ('topic.go', 'line.go', 'unnamed.go', 'mode.sh', 'moved.go'):
            self.write(f'{rules}/{name}', 'old\n')
        self.write(rules + '/BUILD.bazel')
        self.write(route + '/BUILD.bazel', 'control_run_inventory_test(\n    name = "control_run_inventory_test",\n)\n')
        self.write(model + '/BUILD.bazel')
        for path, name in ((route + '/faults/compare-every-subject', 'topic.go'), (route + '/faults/uncut_line', 'line.go'),
                           (model + '/faults/no-epoch', 'topic.go')):
            self.write(path + '.patch', f'--- a/{rules}/{name}\n+++ b/{rules}/{name}\n@@ -1 +1 @@\n-old\n+new\n')
        self.write(route + '/faults/only-the-mode.patch',
                   f'diff --git a/{rules}/mode.sh b/{rules}/mode.sh\nold mode 100644\nnew mode 100755\n')
        self.write(route + '/faults/only-the-name.patch',
                   f'diff --git a/{rules}/moved.go b/{rules}/target.go\nsimilarity index 100%\n'
                   f'rename from {rules}/moved.go\nrename to {rules}/target.go\n')
        self.base = self.commit()
        controls = [f'//{route}:control_{name}' for name in ('compare_every_subject', 'uncut_line')]
        mode, name = (f'//{route}:control_only_the_{part}' for part in ('mode', 'name'))
        cases = (
            ('a named file changed', {'topic.go': 'changed\n'}, controls[:1]),
            ('a named file deleted', {'topic.go': None}, controls[:1]),
            ('two named files changed', {'topic.go': 'changed\n', 'line.go': 'changed\n'}, controls),
            ('an unnamed file changed', {'unnamed.go': 'changed\n'}, []),
            ('the file of a mode change deleted', {'mode.sh': None}, [mode]),
            ('the file that a patch renames deleted', {'moved.go': None}, [name]),
            ('the new name of a renamed file added', {'target.go': 'other\n'}, [name]),
        )
        own = f'source file //{rules}:BUILD.bazel\ngo_test rule //{rules}:copyrules_test\n'
        others = f'source file //{route}:BUILD.bazel\ngo_test rule //{route}:route_test\n'
        rows = others + ''.join(f'go_control_run_test rule {label}\n' for label in (*controls, mode, name))
        heads = []
        for _, files, _ in cases:
            self.git('checkout', '-q', '--detach', self.base)
            for name, data in files.items():
                if data is None:
                    (self.root / rules / name).unlink()
                else:
                    self.write(f'{rules}/{name}', data)
            heads.append(self.commit())
        workspace = self.comparison(own)
        for (change, _, expected), head in zip(cases, heads):
            with self.subTest(change=change):
                self.git('checkout', '-q', '--detach', head)
                selected = self.select(head, own + rows * bool(expected)).stdout.splitlines()
                self.assertEqual(expected, [label for label in selected if label.startswith(f'//{route}:')])
                self.assertIn(f'//{rules}:copyrules_test', selected)
                self.assertEqual([], [label for label in selected if label.startswith(f'//{model}:')])
        self.git('checkout', '-q', '--detach', heads[0])
        self.results(others, path=workspace / 'present')
        rejected = self.select(heads[0], own + others, fails=True)
        self.assertIn('Bazel lists no small nonmanual test at ' + controls[0], rejected.stderr)

    def test_a_patch_whose_files_cannot_be_read(self):
        package, scripts = 'packages/envoy/internal/copyrules', 'packages/envoy/scripts'
        fault, mutant = package + '/faults/broken.patch', self.MUTATED + '/testdata/mutants/broken.patch'
        quoted = f'"a/{package}/\\303\\244.sh" "b/{package}/\\303\\244.sh"'
        self.write(package + '/topic.go', 'old\n')
        for path in (package, scripts):
            self.write(path + '/BUILD.bazel')
        self.base = self.commit()
        parts = [f'//{scripts}:airlock_mutants_apply_part_{part}_test' for part in range(1, 3)]
        own = f'source file //{package}:BUILD.bazel\ngo_test rule //{package}:copyrules_test\n'
        related = f'source file //{scripts}:BUILD.bazel\n' + ''.join(f'sh_test rule {label}\n' for label in parts)
        base = self.base
        for path in (fault, mutant):
            for data in ('index 1111111..2222222 100644\n', f'diff --git {quoted}\nold mode 100644\nnew mode 100755\n'):
                with self.subTest(path=path, data=data):
                    self.git('checkout', '-q', '--detach', base)
                    self.write(path, data)
                    self.base = self.commit()
                    self.write(package + '/topic.go', 'changed\n')
                    head = self.commit()
                    workspace = self.comparison(own + related)
                    selected = self.select(head, own + related, fails=path == fault)
                    if path == fault:
                        self.assertIn(f'Cannot read which files these patches change: {fault}', selected.stderr)
                    else:
                        self.assertEqual(parts, [label for label in selected.stdout.splitlines() if label in parts])
                    self.git('worktree', 'remove', '--force', str(workspace))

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


class SelectionGuardTest(RequiredFixture):
    def test_medium_selects_every_admit_shard(self):
        package = 'packages/daemon/internal/admit'
        self.write(f'{package}/BUILD.bazel')
        self.base = self.commit()
        self.write(f'{package}/admit.go')
        self.write('docs/testing.md')
        labels = [f'//{package}:admit_test_shard_{number}' for number in range(1, 9)]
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
go_test rule //pkg:userns_test_shard_1
'''
        tags = {
            '//pkg:docker_test': ['requires-docker'],
            '//pkg:userns_test_shard_1': ['requires-userns'],
            '//pkg:userns_test_shard_2': ['requires-userns'],
        }
        result = self.select(head, rows, tags=tags, mode=('medium',))
        self.assertEqual(result.stdout.splitlines(), ['//pkg:native_test'])
        self.assertIn('Not run in train pod: //pkg:docker_test (requires-docker)', result.stderr)
        self.assertIn('Not run in train pod: //pkg:userns_test_shard_1 (requires-userns)', result.stderr)
        self.assertIn('Not run in train pod: //pkg:userns_test_shard_2 (requires-userns)', result.stderr)
        self.assertIn('Medium: 1 targets', result.stderr)

        larger = self.select(head, rows, tags=tags, mode=('larger',))
        self.assertEqual(larger.stdout.splitlines(), [
            '//pkg:docker_test', '//pkg:native_test', '//pkg:userns_test_shard_1', '//pkg:userns_test_shard_2',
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
        self.write('bazel-rules.fixture', json.dumps(self.rules(before)))
        self.base = self.commit()
        self.write('bazel-rules.fixture', json.dumps(self.rules(after)))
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
                            ('//p:t_shard_1', '//p:t'), ('//p:t_shard_02', '//p:t_shard_02'),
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

    def test_a_root_module_asks_for_the_vets_of_the_go_trees_that_the_tree_holds(self):
        def rows(*packages):
            return ''.join(f'source file //{package}:BUILD.bazel\n' for package in packages)
        programs = ('dispatch/cmd/server', 'internal/shared')
        self.write('go.mod', 'module example.com/root\n')
        (self.root / 'go.work').unlink()
        for package in programs:
            self.write(package + '/main.go', 'package main\n')
            self.write(package + '/BUILD.bazel')
        without_vets = self.commit()
        self.write('dispatch/BUILD.bazel')
        self.write('internal/BUILD.bazel')
        head = self.commit()
        self.comparison(rows(''))
        labels = self.select(head, rows('', 'dispatch', 'internal', *programs)).stdout.splitlines()
        self.assertLessEqual({f'//{tree}:go_vet_linux' for tree in ('dispatch', 'internal', 'packages/envoy')}, set(labels))
        self.assertEqual([], [label for label in labels if label.startswith('//dispatch/internal')])
        self.git('checkout', '-qf', '--detach', without_vets)
        refused = self.select(without_vets, rows('', *programs), fails=True)
        self.assertIn("Go module '' needs vet coverage", refused.stderr)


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

    def read(self, chosen, *, lost=(), status=0, readers=None):
        """Commit a tree in which //provider:chosen reads this file, and give its graph to a selection: the tests that
        the graph selects for each changed file, and the queries that Bazel answered. readers gives go_tests that read
        //provider:chosen, each with its size."""
        readers = readers or {}
        packages = ('packages/dispatch', 'provider', 'defs', *(label[2:].partition(':')[0] for label in readers))
        sources = {f'//{package}:BUILD.bazel': ('', []) for package in packages}
        self.write('graph.json', json.dumps({
            'targets': {**sources, '//defs:choose.bzl': ('', []), f'//provider:{chosen}': ('', []),
                        '//provider:chosen': ('filegroup', [f'//provider:{chosen}']),
                        self.reader: ('sh_test', ['//provider:chosen']), self.other: ('sh_test', []),
                        **{label: ('go_test', ['//provider:chosen'], size) for label, size in readers.items()}},
            'repositories': self.repositories, 'lost': lost, 'status': status}))
        commit = self.commit()
        workspace = self.work / commit
        self.git('worktree', 'add', '-q', '--detach', str(workspace), commit)
        env = self.env | {'GITHUB_WORKSPACE': str(workspace), 'LEGION_TARGET_BAZEL': str(workspace / 'bazel'),
                          'LEGION_DISPATCH_GRAPH': str(self.cache)}
        with mock.patch.dict(os.environ, env), contextlib.chdir(self.root), contextlib.redirect_stderr(io.StringIO()):
            graph, reads = self.selector['dispatch_graph'](commit, update=True)
        self.broken = self.selector['broken_dispatch_rows'](graph, reads)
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

    def test_a_change_that_a_route_census_reads_selects_it_small_or_medium(self):
        """A route census walks every route of Dispatch and judges what each answers, so a change in a package that an
        answer comes from reaches it, though the change touches no file of its package."""
        tests = 'packages/envoy/internal/dispatch/api/tests'
        censuses = {f'//{tests}/issues:no_database_test': 'small', f'//{tests}/sight:hidden_targets_test': 'medium',
                    f'//{tests}/sight:no_database_test': 'small', f'//{tests}/routes:no_database_test': 'small'}
        builds = [label[2:].partition(':')[0] + '/BUILD.bazel' for label in censuses]
        for build in builds:
            self.write(build)
        selected, queries = self.read('before.txt', readers=censuses)
        self.assertEqual((['whole'], {self.reader, *censuses}), (queries, selected('provider/before.txt')))
        # The graph of another base, made from the kept one, reads the censuses' packages again, and then //provider,
        # which loads what a repository rule makes of a directory.
        for build in builds:
            self.write(build, 'changed')
        selected, queries = self.read('before.txt', readers=censuses)
        self.assertEqual((['packages', 'packages'], {self.reader, *censuses}),
                         (queries, selected('provider/before.txt')))

    def test_a_change_that_a_distant_test_reads_selects_each_of_its_shards_while_it_is_small(self):
        topology, bus = '//packages/envoy/internal/topology', '//packages/envoy/envoybus'
        shards = {f'{topology}:topology_test_shard_{number}' for number in (1, 2)}
        readers = {**dict.fromkeys(shards, 'small'), f'{topology}:other_test': 'small', f'{bus}:envoybus_test': 'medium'}
        for content, answered in (('', ['whole']), ('changed', ['packages', 'packages'])):
            with self.subTest(queries=answered):
                for package in (topology, bus):
                    self.write(f'{package[2:]}/BUILD.bazel', content)
                selected, queries = self.read('before.txt', readers=readers)
                self.assertEqual((answered, {self.reader, *shards}), (queries, selected('provider/before.txt')))

    def test_a_test_of_graph_tests_that_the_base_lacks_is_left_out_of_the_graph(self):
        """Bazel fails a query that names a target or a package that the base lacks. So the graph's query takes the
        tests of GRAPH_TESTS by name from the packages that the base holds: the graph leaves out a test that the base
        lacks, and the selection goes on and takes every test of the graph (broken_dispatch_rows)."""
        tests = 'packages/envoy/internal/dispatch/api/tests'
        routes, sight = f'//{tests}/routes:no_database_test', f'//{tests}/sight:no_database_test'
        for package in {label[2:].partition(':')[0] for label in self.selector['GRAPH_TESTS']}:
            self.write(f'{package}/BUILD.bazel')
        selected, queries = self.read('before.txt', readers={routes: 'small', sight: 'small'})
        self.assertEqual((['whole'], {self.reader, routes, sight}), (queries, selected('provider/before.txt')))
        self.assertIn(f"'//{tests}/routes:caller_reads_1_test'", self.broken)
        self.assertNotIn(f"'{routes}'", self.broken)
        # A base without a package of them: Bazel fails to read it again for the kept graph, and its whole graph leaves
        # the package out.
        (self.root / sight[2:].partition(':')[0] / 'BUILD.bazel').unlink()
        selected, queries = self.read('before.txt', readers={routes: 'small'})
        self.assertEqual((['packages', 'whole'], {self.reader, routes}), (queries, selected('provider/before.txt')))
        self.assertIn(f"'{sight}'", self.broken)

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


class ReachedGraphTestsTest(unittest.TestCase):
    """The required selection takes a medium test of GRAPH_TESTS that a change reaches, also where the change selects
    each package of the graph's tests and so reads no graph. It refuses a change after which the required job would no
    longer run a test of GRAPH_TESTS, and asks the head for no package that it deleted."""
    medium = '//packages/envoy/internal/dispatch/api/tests/sight:hidden_targets_test'
    small = '//packages/envoy/internal/dispatch/api/tests/sight:no_database_test'
    other = '//packages/envoy/internal/dispatch/api/tests/sight:other_medium_test'
    topology = 'packages/envoy/internal/topology'
    distant = f'//{topology}:topology_test_shard_1'
    sight, store = 'packages/envoy/internal/dispatch/api/tests/sight', 'packages/envoy/internal/dispatch/store'

    def setUp(self):
        self.selector = runpy.run_path(str(SCRIPT), run_name='ci_required_reached')
        graph_tests = self.selector['GRAPH_TESTS']
        self.assertIn(self.medium, graph_tests)
        self.assertIn(self.small, graph_tests)
        self.packages = {self.selector['DISPATCH_WEB'], self.store,
                         *(label[2:].partition(':')[0] for label in graph_tests)}
        # A tree's tests, each with its size and tags.
        self.base = {label: ('medium' if label == self.medium else 'small', []) for label in graph_tests}
        self.base.update({f'//{package}:small_test': ('small', []) for package in self.packages})
        self.base[self.other] = ('medium', [])

    def select(self, changed, head_packages, *, head=None, reads_graph=False, reached=(), macros=False, added=(),
               base=None, base_packages=None, broken=''):
        head = self.base if head is None else head
        base = self.base if base is None else base
        old_tree = {package: '100644' for package in (self.packages if base_packages is None else base_packages)}
        new_tree = {package: '100644' for package in head_packages}
        inputs = (changed, changed & new_tree.keys(), set(), set(), {}, old_tree, new_tree, [], False, False,
                  (), {('x',)}, set(), [])
        queries = []

        def rows(query, cwd=None, **_):
            tests = base if cwd else head
            if cwd is None:
                queries.append(query)
            sizes = re.search(r'attr\(size, "\^\(?([a-z|]+)\)?\$"', query)
            found = []
            for package in re.findall(r'//([^\s:]+):\*', query):
                found.append({'type': 'SOURCE_FILE', 'sourceFile': {'name': f'//{package}:BUILD.bazel'}})
                found += [{'type': 'RULE', 'rule': {'name': label, 'ruleClass': 'go_test', 'attribute': [
                    {'name': 'tags', 'stringListValue': tags}]}} for label, (size, tags) in sorted(tests.items())
                          if label[2:].partition(':')[0] == package and (not sizes or size in sizes[1].split('|'))]
            return [(str(row), row) for row in found]

        answers = {
            'changed_inputs': inputs, 'vet_status_pipe': None, 'census_inputs': None, 'census_wanted': False,
            'routes_removed': False, 'mutants_changed': False, 'related_targets': set(), 'path_targets': set(),
            'reads_dispatch_graph': reads_graph, 'dispatch_graph': ({}, set()), 'broken_dispatch_rows': broken,
            'dispatch_readers': set(reached), 'macros_changed': macros, 'go_imports_changed': False,
            'workspace_changed': False, 'comparison_workspace': 'base', 'gazelle_changed': False,
            'vet_native_modules': None, 'build_service': False, 'quarantined': set(), 'check_kept': None,
            'added_graph_tests': set(added), 'typecheck_lists': ({}, {}, {}), 'fault_controls': set(),
        }
        select = self.selector['select']
        patched = {name: mock.Mock(return_value=value) for name, value in answers.items()}
        out = io.StringIO()
        with mock.patch.dict(select.__globals__, {**patched, 'query_rows': rows, 'ALWAYS_REQUIRED': set()}), \
                contextlib.redirect_stdout(out), contextlib.redirect_stderr(io.StringIO()):
            select('base', 'head')
        return set(out.getvalue().split()), queries

    def test_a_reached_medium_test_runs(self):
        selected, _ = self.select({self.store}, self.packages, reads_graph=True, reached={self.medium})
        self.assertEqual({f'//{self.store}:small_test', self.medium}, selected)

    def test_a_change_of_each_graphed_package_runs_the_medium_tests(self):
        selected, _ = self.select(self.packages, self.packages)
        self.assertIn(self.medium, selected)
        self.assertNotIn(self.other, selected)

    def test_a_change_that_keeps_each_test_of_the_graph_passes(self):
        selected, _ = self.select({self.sight}, self.packages, reads_graph=True)
        self.assertEqual({f'//{self.sight}:small_test', self.small}, selected)

    def test_a_change_after_which_the_required_job_would_not_run_a_test_of_the_graph_is_refused(self):
        for label, change in ((self.medium, None), (self.medium, ('medium', ['manual'])),
                              (self.medium, ('large', [])), (self.small, None), (self.small, ('small', ['manual']))):
            for macros in (False, True):
                with self.subTest(label=label, change=change, macros=macros):
                    head = {name: value for name, value in self.base.items() if name != label}
                    if change:
                        head[label] = change
                    with self.assertRaises(SystemExit) as refusal:
                        self.select({self.store} if macros else {self.sight}, self.packages, head=head,
                                    reads_graph=True, macros=macros)
                    self.assertIn(f'GRAPH_TESTS names {label},', str(refusal.exception))

    def test_a_test_of_the_graph_that_the_base_already_lacks_is_none_that_the_change_drops(self):
        tree = {name: value for name, value in self.base.items() if name != self.small}
        selected, _ = self.select({self.sight}, self.packages, head=tree, base=tree, reads_graph=True)
        self.assertEqual({f'//{self.sight}:small_test'}, selected)

    def test_removing_a_test_of_the_graph_that_the_base_holds_at_any_size_is_refused(self):
        for size, tags in (('small', ['manual']), ('large', [])):
            with self.subTest(size=size, tags=tags):
                base = {**self.base, self.small: (size, tags)}
                head = {name: value for name, value in base.items() if name != self.small}
                with self.assertRaises(SystemExit) as refusal:
                    self.select({self.sight}, self.packages, head=head, base=base, reads_graph=True)
                self.assertIn(f'GRAPH_TESTS names {self.small},', str(refusal.exception))
                selected, _ = self.select({self.sight}, self.packages, head=base, base=base, reads_graph=True)
                self.assertNotIn(self.small, selected)

    def test_a_change_that_deletes_the_package_of_a_test_of_the_graph_is_refused(self):
        with self.assertRaises(SystemExit) as refusal:
            self.select({self.store, self.sight}, self.packages - {self.sight}, reads_graph=True)
        self.assertIn(f'The change removes the package of {self.medium}', str(refusal.exception))

    def test_a_reached_test_whose_package_the_head_deleted_is_not_asked_of_the_head(self):
        web = self.selector['DISPATCH_WEB']
        selected, queries = self.select({self.store, web}, self.packages - {web}, reads_graph=True,
                                        reached={f'//{web}:small_test'})
        self.assertEqual({f'//{self.store}:small_test'}, selected)
        self.assertEqual([], [query for query in queries if f'//{web}:' in query])

    def test_a_label_that_the_change_adds_must_be_a_test_that_the_required_job_runs(self):
        routes = 'packages/envoy/internal/dispatch/api/tests/routes'
        for label, head_packages, refused in ((f'//{routes}:typo_test', self.packages, True),
                                              ('//packages/nowhere:census_test', self.packages, True),
                                              (f'//{routes}:small_test', self.packages, False)):
            with self.subTest(label=label):
                if refused:
                    with self.assertRaises(SystemExit) as refusal:
                        self.select({self.store}, head_packages, reads_graph=True, added={label})
                    self.assertIn(f'GRAPH_TESTS names {label},', str(refusal.exception))
                else:
                    self.assertEqual({f'//{self.store}:small_test'},
                                     self.select({self.store}, head_packages, reads_graph=True, added={label})[0])

    def moved(self, label):
        """The label at which a tree holds a test of sight once Dispatch's packages stand at DISPATCH_MODULE."""
        dispatch, module = self.selector['DISPATCH'], self.selector['DISPATCH_MODULE']
        return label.replace(f'//{dispatch}/', f'//{module}/') if label.startswith(f'//{self.sight}:') else label

    def test_a_test_of_the_graph_at_dispatch_internal_runs_where_the_tree_holds_it(self):
        """GRAPH_TESTS names each census below DISPATCH, and a tree can hold its package at DISPATCH_MODULE: first the
        change that moves it there, then a change on a base that holds it there."""
        moved_tree = {self.moved(label): value for label, value in self.base.items()}
        moved_sight = self.moved(f'//{self.sight}:x')[2:].partition(':')[0]
        moved_packages = self.packages - {self.sight} | {moved_sight}
        medium, small = self.moved(self.medium), self.moved(self.small)
        with self.subTest(tree='head'):
            selected, _ = self.select({self.store, self.sight, moved_sight}, moved_packages, head=moved_tree,
                                      reads_graph=True, reached={self.medium})
            self.assertEqual({f'//{self.store}:small_test', f'//{moved_sight}:small_test', small, medium}, selected)
        with self.subTest(tree='base and head'):
            selected, _ = self.select({self.store}, moved_packages, head=moved_tree, base=moved_tree,
                                      base_packages=moved_packages, reads_graph=True, reached={medium})
            self.assertEqual({f'//{self.store}:small_test', medium}, selected)

    def test_a_test_that_graph_tests_names_at_dispatch_internal_is_kept_like_the_others(self):
        """The changed packages are compared by their names below DISPATCH, so a label at DISPATCH_MODULE is too."""
        moved_tree = {self.moved(label): value for label, value in self.base.items()}
        moved_packages = {label[2:].partition(':')[0] for label in moved_tree}
        named = {self.moved(label) for label in self.selector['GRAPH_TESTS']}
        medium = self.moved(self.medium)
        head = {label: value for label, value in moved_tree.items() if label != medium}
        with mock.patch.dict(self.selector['select'].__globals__, {'GRAPH_TESTS': named}):
            with self.assertRaises(SystemExit) as refusal:
                self.select({self.sight}, moved_packages, head=head, base=moved_tree, base_packages=moved_packages,
                            reads_graph=True)
            self.assertIn(f'GRAPH_TESTS names {medium},', str(refusal.exception))
            web, reads = self.selector['DISPATCH_WEB'], self.selector['reads_dispatch_graph']
            distant = {label[2:].partition(':')[0] for label in self.selector['DISTANT_TESTS']}
            self.assertFalse(reads(moved_packages | distant, {web: '100644'}, {(web, 'x')}))
            self.assertTrue(reads(moved_packages, {web: '100644'}, {(web, 'x')}))

    def select_beside_topology(self, changed, head=None, **arguments):
        """A selection where both trees also hold the package of a distant test and of another one."""
        packages = self.packages | {self.topology}
        base = {**self.base, self.distant: ('small', []), f'//{self.topology}:small_test': ('small', [])}
        return self.select(changed, packages, head=base if head is None else head(base), base=base,
                           base_packages=packages, reads_graph=True, **arguments)[0]

    def test_a_graph_without_a_row_selects_each_distant_test_that_the_base_holds(self):
        selected = self.select_beside_topology({self.store}, broken='The graph lacks a row.')
        self.assertIn(self.distant, selected)
        self.assertNotIn(f'//{self.topology}:small_test', selected)

    def test_a_change_may_remove_a_test_beside_a_distant_one_but_not_the_distant_one(self):
        def without(label):
            return lambda base: {name: value for name, value in base.items() if name != label}
        other = f'//{self.topology}:small_test'
        self.assertEqual({self.distant}, self.select_beside_topology({self.topology}, without(other)))
        with self.assertRaises(SystemExit) as refusal:
            self.select_beside_topology({self.topology}, without(self.distant))
        self.assertIn('a label that RELATED_TESTS or DISTANT_TESTS names', str(refusal.exception))

    def test_the_check_of_the_kept_graph_names_each_distant_test_that_the_graph_lacks(self):
        check, distant = self.selector['check_dispatch_graph'], self.selector['DISTANT_TESTS']
        held = {label for label in distant if label != self.selector['public_test'](self.distant)}
        for tests, refused in (({*held, self.distant}, False), (held, True)):
            with self.subTest(refused=refused), mock.patch.dict(check.__globals__, {
                    'keep_dispatch_graph': lambda base, tests=tests: ({'tests': sorted(tests)}, set()),
                    'broken_dispatch_rows': lambda graph, reads: None}):
                if refused:
                    with self.assertRaises(SystemExit) as refusal:
                        check('base')
                    self.assertIn(f"no small test ['//{self.topology}:topology_test']", str(refusal.exception))
                else:
                    check('base')

    def test_the_distant_tests_stay_few(self):
        """Each costs the required job up to a second on a change that reaches it, and one change can reach them all. To
        add one to a full list, take one out."""
        self.assertLessEqual(len(self.selector['DISTANT_TESTS']), 30)

    def test_the_graph_takes_a_distant_test_and_its_shards_by_name(self):
        query = self.selector['dispatch_graph_query'](
            {f'{package}/BUILD.bazel'.lstrip('/'): ('100644', '0') for package in ('', self.topology)})
        names, pool = re.search(r'filter\("([^"]*)", set\(([^)]*)\)\)', query).groups()
        self.assertEqual(['//:*', f'//{self.topology}:*'], pool.split())
        for name, taken in (('topology_test', True), ('topology_test_shard_12', True), ('topology_test_shard_0', False),
                            ('topology_test_webhook', False), ('other_test', False)):
            with self.subTest(name=name):
                self.assertEqual(taken, bool(re.search(names, f'//{self.topology}:{name}')))

    def test_the_graph_takes_a_test_of_graph_tests_at_dispatch_internal(self):
        moved_sight = self.moved(f'//{self.sight}:x')[2:].partition(':')[0]
        query = self.selector['dispatch_graph_query']({f'{moved_sight}/BUILD.bazel': ('100644', '0')})
        self.assertIn(f'//{moved_sight}:*', query)
        self.assertNotIn(f'//{self.sight}:*', query)
        names = re.search(r'filter\("\^\((.*)\)\$"', query)[1]
        self.assertTrue(re.fullmatch(names, self.moved(self.medium)))
        self.assertTrue(self.selector['graph_test'](self.moved(self.medium), 'go_test'))


class AddedGraphTestsTest(unittest.TestCase):
    """The comparison base's selector reads the labels that the tested selector adds to GRAPH_TESTS from its syntax
    tree, without running it, and refuses a tested selector whose GRAPH_TESTS that reading cannot see."""
    legiond = "LEGIOND_TEST = '//packages/daemon/cmd/legiond:legiond_test'\n"
    graph = 'GRAPH_TESTS = {LEGIOND_TEST, *ROUTE_CENSUSES}\n'

    def setUp(self):
        self.selector = runpy.run_path(str(SCRIPT), run_name='ci_required_added')
        self.known = sorted(self.selector['ROUTE_CENSUSES'])[0]

    def read(self, source):
        return self.selector['registered_graph_tests'](ast.parse(source))

    def test_the_selector_reads_its_own_graph_tests(self):
        self.assertEqual(self.selector['GRAPH_TESTS'], self.read(SCRIPT.read_text()))

    def test_a_selector_with_no_graph_tests_adds_none(self):
        self.assertEqual(set(), self.read('X = 1\n'))

    def test_a_changed_legiond_test_is_a_label_that_the_change_adds(self):
        source = (self.legiond.replace('legiond_test', 'other_test') + f'ROUTE_CENSUSES = {{{self.known!r}}}\n' +
                  self.graph)
        self.assertEqual({'//packages/daemon/cmd/legiond:other_test', self.known}, self.read(source))

    def test_graph_tests_that_the_reading_cannot_see_are_refused(self):
        censuses = f'ROUTE_CENSUSES = {{{self.known!r}}}\n'
        for source in (self.legiond + censuses + self.graph + 'ROUTE_CENSUSES.add("//new:census_test")\n',
                       self.legiond + censuses + self.graph + 'GRAPH_TESTS |= {"//new:census_test"}\n',
                       self.legiond + censuses + 'GRAPH_TESTS = {LEGIOND_TEST, *ROUTE_CENSUSES, "//new:census_test"}\n',
                       self.legiond + censuses + censuses + self.graph,
                       "LEGIOND_TEST = '//a:' + 'b_test'\n" + censuses + self.graph,
                       self.legiond + "ROUTE_CENSUSES = {f'//new:{name}' for name in ('census_test',)}\n" + self.graph):
            with self.subTest(source=source):
                with self.assertRaises(SystemExit) as refusal:
                    self.read(source)
                self.assertIn('in .github/scripts/ci-required.py must be', str(refusal.exception))

    def test_the_labels_that_the_tested_selector_adds(self):
        path = self.selector['SELECTOR']
        with tempfile.TemporaryDirectory() as tree:
            def commit(text):
                target = Path(tree, path)
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(text)
                subprocess.run(['git', '-C', tree, 'add', '-A'], check=True)
                subprocess.run(['git', '-C', tree, '-c', 'user.name=t', '-c', 'user.email=t@t', 'commit', '-qm', 'x',
                                '--allow-empty'], check=True)
                return subprocess.check_output(['git', '-C', tree, 'rev-parse', 'HEAD'], text=True).strip()

            subprocess.run(['git', 'init', '-q', tree], check=True)
            base = commit(self.legiond + f'ROUTE_CENSUSES = {{{self.known!r}}}\n' + self.graph)
            same = commit(self.legiond + f'ROUTE_CENSUSES = {{{self.known!r}}}\n' + self.graph)
            added = commit('X = 1\n' + self.legiond + f'ROUTE_CENSUSES = {{{self.known!r}, "//new:census_test"}}\n' +
                           self.graph)
            cwd = os.getcwd()
            os.chdir(tree)
            try:
                self.assertEqual(set(), self.selector['added_graph_tests'](base, same))
                self.assertEqual({'//new:census_test'}, self.selector['added_graph_tests'](base, added))
            finally:
                os.chdir(cwd)


class MacroChangeTest(unittest.TestCase):
    """A changed .scl file counts as a macro change, as a .bzl file does: Bazel loads both into BUILD files."""

    def test_a_changed_bzl_or_scl_file_is_a_macro_change(self):
        selector = runpy.run_path(str(SCRIPT), run_name='ci_required_macros')
        with tempfile.TemporaryDirectory() as tree:
            def commit(name, text):
                Path(tree, name).write_text(text)
                subprocess.run(['git', '-C', tree, 'add', '-A'], check=True)
                subprocess.run(['git', '-C', tree, '-c', 'user.name=t', '-c', 'user.email=t@t', 'commit', '-qm', 'x'],
                               check=True)
                return subprocess.check_output(['git', '-C', tree, 'rev-parse', 'HEAD'], text=True).strip()

            subprocess.run(['git', 'init', '-q', tree], check=True)
            commits = [commit('notes.txt', '1'), commit('notes.txt', '2'), commit('defs.scl', 'A = 1\n'),
                       commit('defs.bzl', 'B = 1\n')]
            cwd = os.getcwd()
            os.chdir(tree)
            try:
                self.assertEqual([False, True, True], [selector['macros_changed'](before, after)
                                                       for before, after in zip(commits, commits[1:])])
            finally:
                os.chdir(cwd)
