import contextlib
import hashlib
import importlib.util
import json
import math
import os
import re
import runpy
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import yaml

SCRIPT = Path(__file__).absolute().with_name('ci-required.py')
WORKFLOWS = SCRIPT.parents[1] / 'workflows'


def load_tests(loader, tests, pattern):
    separate = set(os.environ.get('CI_REQUIRED_SEPARATE', '').split())
    if not separate:
        return tests
    return unittest.TestSuite(case for suite in tests for case in suite if case.id().rpartition('.')[0] not in separate)


def github_number(value):
    if value is None or isinstance(value, (bool, int, float)):
        return float(value or 0)
    if isinstance(value, str):
        try:
            return float(value) if value.strip() else 0.0
        except ValueError:
            return math.nan
    return math.nan


def github_truthy(value):
    if isinstance(value, float) and math.isnan(value):
        return False
    return value not in (None, False, 0, '')


def github_unwrap(expression):
    expression = expression.strip()
    if expression.startswith('${{') and expression.endswith('}}'):
        expression = expression[3:-2]
    return expression


def github_value(expression, context, status=None):
    expression = github_unwrap(expression)
    tokens = re.findall(r"==|!=|&&|\|\||[()!]|'[^']*'|[\w.-]+", expression)
    if re.sub(r'\s', '', ''.join(tokens)) != re.sub(r'\s', '', expression):
        raise ValueError(f'unsupported expression: {expression}')
    position = 0

    def peek():
        return tokens[position] if position < len(tokens) else None

    def take():
        nonlocal position
        position += 1
        return tokens[position - 1]

    def operand():
        token = take()
        if token == '!':
            return not github_truthy(operand())
        if token == '(':
            value = either()
            if take() != ')':
                raise ValueError(f'unbalanced expression: {expression}')
            return value
        if token.startswith("'"):
            return token[1:-1]
        if token in ('true', 'false', 'null'):
            return {'true': True, 'false': False, 'null': None}[token]
        if peek() == '(':
            take()
            if take() != ')':
                raise ValueError(f'unsupported call in expression: {expression}')
            return status[token]
        value = context
        for part in token.split('.'):
            value = value.get(part) if isinstance(value, dict) else None
        return value

    def equal(left, right):
        if isinstance(left, str) and isinstance(right, str):
            return left.lower() == right.lower()
        if type(left) is type(right):
            return left == right
        return github_number(left) == github_number(right)

    def comparison():
        left = operand()
        while peek() in ('==', '!='):
            negate = take() == '!='
            left = equal(left, operand()) != negate
        return left

    def both():
        value = comparison()
        while peek() == '&&':
            take()
            right = comparison()
            value = right if github_truthy(value) else value
        return value

    def either():
        value = both()
        while peek() == '||':
            take()
            right = both()
            value = value if github_truthy(value) else right
        return value

    result = either()
    if position != len(tokens):
        raise ValueError(f'trailing tokens in expression: {expression}')
    return result


def github_if(expression, context, results=(), cancelled=False):
    status = {
        'always': True,
        'cancelled': cancelled,
        'failure': not cancelled and 'failure' in results,
        'success': not cancelled and all(result == 'success' for result in results),
    }
    expression = github_unwrap(expression)
    if not re.search(r'\b(?:always|cancelled|failure|success)\s*\(', expression):
        expression = f'success() && ({expression})'
    return github_truthy(github_value(expression, context, status))



class RequiredFixture(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        self.env = dict(os.environ, GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull,
                        BAZEL=str(self.root / 'bazel'))
        for name in ('GITHUB_WORKSPACE', 'GITHUB_ACTIONS', 'LEGION_TARGET_BAZEL', 'LEGION_VET_STATUS_FD'):
            self.env.pop(name, None)
        self.git('init', '-q')
        self.git('config', 'user.email', 'test@example.com')
        self.git('config', 'user.name', 'test')
        self.write('bazel', r'''#!/bin/sh
set -eu
printf "%s\n" "$@" > query
case "$*" in
    *'attr(size,'*)
        cat results
        case "$*" in
            *'//bazel/go:check_go_'*)
                guard=${*#*'//bazel/go:'}
                guard=${guard%%[ )]*}
                pattern=${*#*'attr(size, "'}
                pattern=${pattern%%'"'*}
                if [ -n "${WORKSPACE_GUARD_SIZE:-}" ] && printf '%s\n' "$WORKSPACE_GUARD_SIZE" | grep -Eq "$pattern"; then
                    printf '\n{"type":"RULE","rule":{"name":"//bazel/go:%s","ruleClass":"sh_test"}}\n' "$guard"
                fi
                ;;
        esac
        case "$*" in
            *'kind("^workspace_gazelle_test rule$", //:*)'*'attr(size, "^small$"'*)
                if [ -f gazelle ]; then printf '\n%s\n' "$(cat gazelle)"; fi
                ;;
        esac
        case "$*" in
            *'//scripts:*'*)
                if [ -f script_tests ]; then printf '\n%s\n' "$(cat script_tests)"; fi
                ;;
        esac
        ;;
    *'kind(".* rule$", $pool)'*) cat present ;;
    *) exit 2 ;;
esac
exit "${STATUS:-0}"
''')
        (self.root / 'bazel').chmod(0o755)
        selector = SCRIPT.read_text().replace(
            'KNOWN_FAILURES = {', "KNOWN_FAILURES = {'//scripts:known_failure',", 1)
        self.write('.github/scripts/ci-required.py', selector)
        self.write('.github/changelog-packages', 'packages/envoy\nplugins/one\n')
        for path in ('BUILD.bazel', 'scripts/BUILD', 'pkg/BUILD.bazel', 'pkg/nested/BUILD',
                     'packages/daemon/sub/BUILD.bazel', 'packages/envoy/sub/BUILD.bazel',
                     'packages/envoy/infra/sub/BUILD.bazel', 'pkg/old', 'pkg/nested/removed'):
            self.write(path)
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

    def stub_go(self):
        self.write('bin/go', r'''#!/bin/sh
set -eu
test -z "${LEGION_VET_STATUS_FD+x}"
if [ -n "${CHECK_FD:-}" ] && [ -p "/proc/self/fd/$CHECK_FD" ]; then exit 77; fi
if [ "${GO_FAIL:-}" = interrupted ]; then kill -TERM "$$"; fi
echo "$PWD $GOWORK $GOENV $GOTOOLCHAIN $*" >> "$GO_LOG"
echo "diagnostic from $1" >&2
if [ "$1" = list ] && [ "${GO_FAIL:-}" = empty ]; then
    printf ' \n'
else
    echo "output from $1"
fi
if [ "$1" = "${GO_FAIL:-}" ]; then exit 23; fi
''')
        (self.root / 'bin/go').chmod(0o755)
        log = self.root / 'go.log'
        self.env.update(PATH=f'{self.root}/bin:{self.env["PATH"]}', GO_LOG=str(log), GO_FAIL='',
                        GOWORK='auto', GOENV='inherited', GOTOOLCHAIN='local')
        return log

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
    def test_guide_paths_match_the_guide_test_inputs(self):
        guide = runpy.run_path(str(SCRIPT))['is_guide']
        for path in ('AGENTS.md', 'CONTRIBUTING.md', 'scripts/e2e/README.md', 'docs/testing.md',
                     'docs/kubernetes.md', 'docs/rollbacks/a.md', 'docs/testing/a.md',
                     'docs/kubernetes/a.md', 'docs/site/src/content/docs/dispatch/server/a.md',
                     'scripts/e2e/docs/nested/a.md', 'packages/envoy/AGENTS.md',
                     'packages/envoy/cmd/dispatch/README.md', 'ARCHITECTURE.md', 'pkg/ARCHITECTURE.md'):
            self.assertTrue(guide(path, 'scripts'), path)
        for path in ('README.md', 'pkg/AGENTS.md', 'docs/testing.md.bak', 'docs/testing/sub/a.md',
                     'docs/testing-other/a.md', 'docs/rollbacks/a.txt', 'pkg/NOT_ARCHITECTURE.md',
                     'docs/site/src/content/docs/dispatch/client/a.md', 'scripts/e2e/docs-old/a.md'):
            self.assertFalse(guide(path, 'scripts'), path)

    def test_e2e_docs_glob_stops_at_child_packages_on_both_sides(self):
        inputs = runpy.run_path(str(SCRIPT))['changed_inputs']
        directory = 'scripts/e2e/docs/nested'
        guide = {'bun_test_semantic_line_breaks_guides'}
        self.write(directory + '/sample.md')
        parent = self.commit()
        self.write(directory + '/BUILD.bazel')
        self.write(directory + '/sample.md', 'moved into child')
        child = self.commit()
        self.write(directory + '/sample.md', 'changed in child')
        changed = self.commit()
        (self.root / directory / 'BUILD.bazel').unlink()
        self.write(directory + '/sample.md', 'back in parent')
        restored = self.commit()
        with contextlib.chdir(self.root):
            for base, head, expected in ((parent, child, guide), (child, changed, set()), (changed, restored, guide)):
                with self.subTest(base=base, head=head):
                    self.git('checkout', '-q', '--detach', head)
                    self.assertEqual(expected, inputs(base, head)[-1])

    def test_a_guide_selects_only_its_check_from_scripts_in_required_ci(self):
        target = '//scripts:bun_test_semantic_line_breaks_guides'
        self.results(f'source file //scripts:BUILD\nbun_test rule {target}\nbun_test rule //scripts:other',
                     path='script_tests')
        self.write('CONTRIBUTING.md')
        self.base = self.commit()
        self.write('CONTRIBUTING.md', 'changed')
        changed = self.commit()
        self.write('CONTRIBUTING.md')
        self.write('nested/ARCHITECTURE.md')
        added = self.commit()
        (self.root / 'nested/ARCHITECTURE.md').unlink()
        (self.root / 'CONTRIBUTING.md').rename(self.root / 'README.md')
        renamed = self.commit()
        self.write('CONTRIBUTING.md')
        unrelated = self.commit()
        root = 'source file //:BUILD.bazel\nsh_test rule //:unit'
        self.comparison(root)
        for head in (changed, added, renamed):
            with self.subTest(head=head):
                self.git('checkout', '-q', '--detach', head)
                self.assertEqual(['//:unit', target], self.select(head, root).stdout.splitlines())
        self.git('checkout', '-q', '--detach', unrelated)
        self.assertEqual(['//:unit'], self.select(unrelated, root).stdout.splitlines())
        self.git('checkout', '-q', '--detach', changed)
        self.assertEqual('', self.select(changed, 'source file //:BUILD.bazel', mode=('larger',)).stdout)

    def test_rename_deletion_and_root(self):
        (self.root / 'pkg/old').rename(self.root / 'scripts/new\n-file')
        (self.root / 'pkg/nested/removed').unlink()
        self.write('.github/scripts/ci-required.py', 'raise SystemExit(99)')
        head = self.commit()
        self.comparison('''source file //:BUILD.bazel
source file //pkg:BUILD.bazel
source file //pkg/nested:BUILD
source file //scripts:BUILD
''')
        result = self.select(head, '''source file //:BUILD.bazel
source file //pkg:BUILD.bazel
source file //pkg/nested:BUILD
source file //scripts:BUILD
sh_test rule //scripts:known_failure
sh_test rule //scripts:known_failure_extra
sh_test rule //pkg/nested:unit_shard_2
sh_test rule //:root_test
sh_test rule //pkg/nested:unit
''')
        self.assertEqual(['//:root_test', '//pkg/nested:unit', '//pkg/nested:unit_shard_2',
                          '//scripts:known_failure_extra'], result.stdout.splitlines())
        self.assertIn('fails on main): //scripts:known_failure\n', result.stderr)
        self.assertNotIn('bun_test_e2e_guide_links', result.stderr)
        query = (self.root / 'query').read_text()
        self.assertIn('set(//:* //pkg:* //pkg/nested:* //scripts:*)', query)
        self.assertIn('attr(size, "^small$"', query)
        self.assertIn('--package_path=%workspace%', query)
        self.assertNotIn('//...', query)
        self.assertNotIn(':all', query)

    def test_package_build_file_selects_gazelle(self):
        gazelle_labels = ['//:gazelle_test', '//:renamed_gazelle_check']
        self.write('gazelle', '\n'.join(json.dumps({
            'type': 'RULE',
            'rule': {'name': label, 'ruleClass': 'workspace_gazelle_test'},
        }) for label in gazelle_labels))
        self.base = self.commit()
        self.write('pkg/BUILD.bazel', '# changed\n')
        head = self.commit()
        rows = 'source file //pkg:BUILD.bazel\n'
        self.comparison(rows)
        self.assertEqual(gazelle_labels, self.select(head, rows).stdout.splitlines())
        self.assertEqual([], self.select(head, rows, mode=('larger',)).stdout.splitlines())
        self.assertNotIn('workspace_gazelle_test', (self.root / 'query').read_text())

    def test_a_change_gazelle_reads_beyond_build_files_selects_gazelle(self):
        self.write('gazelle', json.dumps({'type': 'RULE', 'rule': {'name': '//:gazelle_test', 'ruleClass': 'workspace_gazelle_test'}}))
        self.write('pkg/lib.go', 'package pkg\n\nimport "fmt"\n')
        self.write('pkg/README.md')
        self.write('pkg/testdata/fixture.go', 'package fixture\n')
        self.write('gen/testdata/wrapped/BUILD.bazel')
        self.write('gen/testdata/wrapped/case_test.go', 'package wrapped\n')
        self.write('patches/gazelle-order-importpaths.patch')
        base = self.base = self.commit()
        cases = (
            ('pkg/lib.go', 'package pkg\n\nimport "strings"\n', '//pkg:BUILD.bazel', True),
            ('pkg/go.sum', '', '//pkg:BUILD.bazel', True),
            ('pkg/static/page.html', '', '//pkg:BUILD.bazel', True),
            ('pkg/old', None, '//pkg:BUILD.bazel', True),
            ('gen/testdata/wrapped/case_test.go', 'package wrapped\n\nimport "testing"\n',
             '//gen/testdata/wrapped:BUILD.bazel', True),
            ('patches/gazelle-order-importpaths.patch', 'changed', '//:BUILD.bazel', True),
            ('pkg/README.md', 'changed', '//pkg:BUILD.bazel', False),
            ('pkg/testdata/fixture.go', 'package fixture\n\nimport "os"\n', '//pkg:BUILD.bazel', False),
            ('pkg/nested/notes.md', '', '//pkg/nested:BUILD', False),
            ('scripts/notes.md', '', '//scripts:BUILD', False),
        )
        heads = []
        for path, data, _, _ in cases:
            self.git('checkout', '-q', '--detach', base)
            if data is None:
                (self.root / path).unlink()
            else:
                self.write(path, data)
            heads.append(self.commit())
        for (path, _, build, selected), head in zip(cases, heads):
            with self.subTest(path=path):
                self.git('checkout', '-q', '--detach', head)
                package = build.partition(':')[0]
                workspace = self.comparison(f'source file {build}\n')
                result = self.select(head, f'source file {build}\nsh_test rule {package}:unit\n')
                query = (self.root / 'query').read_text()
                larger = self.select(head, f'source file {build}\n', mode=('larger',))
                self.git('worktree', 'remove', '--force', str(workspace))
                self.assertEqual(['//:gazelle_test'] * selected + [f'{package}:unit'], result.stdout.splitlines())
                self.assertEqual(selected, 'workspace_gazelle_test' in query)
                self.assertEqual('', larger.stdout)

    def test_fence_inputs_select_only_the_model_from_its_package(self):
        root = 'packages/envoy/internal/dispatch'
        model = root + '/legion/fencemodel'
        target = f'//{model}:formal_model_dispatch_fence'
        for package in [root + '/' + name for name in ('legion', 'api', 'api/apicode', 'api/core', 'store', 'processes')]:
            self.write(package + '/BUILD.bazel')
            self.write(package + '/changed.go')
        self.write(model + '/BUILD.bazel')
        self.base = self.commit()
        self.write(root + '/store/migrations/new.sql')
        head = self.commit()
        rows = f'''source file //{root}/store:BUILD.bazel
source file //{model}:BUILD.bazel
service_test rule {target}
sh_test rule //{model}:unrelated
go_test rule //{root}/store:store_test
'''
        self.comparison(rows)
        self.assertEqual([target, f'//{root}/store:store_test', '//packages/envoy:go_vet_darwin',
                          '//packages/envoy:go_vet_linux'], self.select(head, rows).stdout.splitlines())
        self.assertNotIn(f'Changed package: //{model}', self.select(head, rows).stderr)
        self.assertEqual('', self.select(head, f'source file //{root}/store:BUILD.bazel\n', mode=('larger',)).stdout)

    def test_a_change_of_the_api_core_alone_selects_the_fence_model(self):
        root = 'packages/envoy/internal/dispatch'
        model = root + '/legion/fencemodel'
        target = f'//{model}:formal_model_dispatch_fence'
        for package in (root + '/api/core', model):
            self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write(root + '/api/core/legion_fence.go')
        head = self.commit()
        rows = f'''source file //{root}/api/core:BUILD.bazel
source file //{model}:BUILD.bazel
service_test rule {target}
'''
        self.comparison(rows)
        self.assertIn(target, self.select(head, rows).stdout.splitlines())

    def test_missing_fence_package_does_not_hide_ordinary_tests(self):
        package = 'packages/envoy/internal/dispatch/legion'
        self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write(package + '/fence.go')
        head = self.commit()
        rows = f'source file //{package}:BUILD.bazel\ngo_test rule //{package}:unit\n'
        self.comparison(rows)
        self.assertIn(f'//{package}:unit', self.select(head, rows).stdout.splitlines())
        self.assertNotIn('fencemodel', (self.root / 'query').read_text())

    def test_shared_model_config_selects_exact_model_families_and_rejects_demotion(self):
        dispatch = 'packages/envoy/internal/dispatch'
        fence = dispatch + '/legion/fencemodel'
        outbox = dispatch + '/outbox'
        packages = ['tests/models', fence, outbox]
        for package in packages:
            self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write('tests/models/manifest.json')
        head = self.commit()
        target = f'//{fence}:formal_model_dispatch_fence'
        labels = [target, *(f'//{outbox}:' + name for name in (
            'formal_model_publish_order', 'formal_model_publish_order_small', 'formal_model_publish_order_release',
            'formal_model_publish_order_handover', 'formal_model_publish_order_typecheck', 'outbox_publish_order_model_test',
        ))]
        rows = ''.join(f'source file //{package}:BUILD.bazel\n' for package in packages)
        rows += ''.join(f'sh_test rule {label}\n' for label in labels + [f'//{outbox}:other_test'])
        self.comparison(rows)
        self.assertEqual(sorted(labels), self.select(head, rows).stdout.splitlines())
        self.results(f'source file //{fence}:BUILD.bazel\nsh_test rule {target}\n', path='present')
        result = self.select(head, rows, tags={target: ['manual']}, fails=True)
        self.assertIn('no longer small and nonmanual: ' + target, result.stderr)

    def test_module_uses_its_own_vets_once_even_without_tests(self):
        self.write('packages/envoy/infra/sub/new')
        self.write('packages/envoy/infra/sub/other')
        head = self.commit()
        build = 'source file //packages/envoy/infra/sub:BUILD.bazel\n'
        self.comparison(build)
        result = self.select(head, build)
        self.assertEqual(['//packages/envoy/infra:go_vet_darwin', '//packages/envoy/infra:go_vet_live'],
                         result.stdout.splitlines())

    def test_a_changelog_entry_selects_its_own_test_and_not_its_package(self):
        entries = ('packages/envoy/.changes/unreleased/INFRA-1-Fixed.yaml', 'plugins/one/.changes/unreleased/one.yaml')
        for path in ('packages/envoy/BUILD.bazel', 'plugins/one/BUILD.bazel'):
            self.write(path)
        commits = [self.commit()]
        for operation in ('add', 'change', 'delete'):
            for entry in entries:
                if operation == 'delete':
                    (self.root / entry).unlink()
                else:
                    self.write(entry, operation)
            commits.append(self.commit())
        for self.base, head in zip(commits, commits[1:]):
            with self.subTest(head=head):
                self.git('checkout', '-q', '--detach', head)
                workspace = self.comparison('')
                self.assertEqual('//:changelog_fragments_test\n', self.select(head).stdout)
                self.assertEqual('', self.select(head, mode=('larger',)).stdout)
                self.assertFalse((self.root / 'query').exists())
                self.git('worktree', 'remove', '--force', str(workspace))

    def test_a_changelog_entry_beside_other_files_adds_only_its_test(self):
        self.write('packages/envoy/BUILD.bazel')
        self.base = self.commit()
        self.write('packages/envoy/.changes/unreleased/INFRA-1-Fixed.yaml')
        self.write('pkg/new')
        head = self.commit()
        build = 'source file //pkg:BUILD.bazel\n'
        self.comparison(build)
        result = self.select(head, build + 'sh_test rule //pkg:unit\n')
        self.assertEqual(['//:changelog_fragments_test', '//pkg:unit'], result.stdout.splitlines())

    def test_another_file_beside_the_entries_selects_its_package(self):
        self.write('packages/envoy/BUILD.bazel')
        commits = [self.commit()]
        for path in ('.changes/v1.0.0.md', '.changes/unreleased/sub/one.yaml', '.changes/unreleased/one.go',
                     '.changie.yaml', 'internal/packages/envoy/.changes/unreleased/one.yaml'):
            self.write(f'packages/envoy/{path}')
            commits.append(self.commit())
        link = self.root / 'packages/envoy/.changes/unreleased/link.yaml'
        link.symlink_to('one.go')
        commits.append(self.commit())
        link.unlink()
        self.write('packages/envoy/.changes/unreleased/link.yaml')
        commits.append(self.commit())
        build = 'source file //packages/envoy:BUILD.bazel\n'
        for self.base, head in zip(commits, commits[1:]):
            with self.subTest(path=self.git('diff', '--name-only', self.base, head)):
                self.git('checkout', '-q', '--detach', head)
                workspace = self.comparison(build)
                self.assertEqual(['//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux', '//packages/envoy:unit'],
                                 self.select(head, build + 'sh_test rule //packages/envoy:unit\n').stdout.splitlines())
                self.git('worktree', 'remove', '--force', str(workspace))

    def test_an_entry_that_the_changelog_test_does_not_read_selects_its_package(self):
        self.write('pkg/.changes/unreleased/one.yaml')
        head = self.commit()
        build = 'source file //pkg:BUILD.bazel\n'
        self.comparison(build)
        result = self.select(head, build + 'sh_test rule //pkg:unit\n')
        self.assertEqual(['//pkg:unit'], result.stdout.splitlines())

    def test_without_the_list_of_changelog_packages_an_entry_selects_its_package(self):
        self.write('plugins/one/BUILD.bazel')
        self.base = self.commit()
        self.write('plugins/one/.changes/unreleased/one.yaml')
        head = self.commit()
        build = 'source file //plugins/one:BUILD.bazel\n'
        workspace = self.comparison(build)
        (workspace / '.github/changelog-packages').unlink()
        result = self.select(head, build + 'sh_test rule //plugins/one:unit\n')
        self.assertEqual(['//plugins/one:unit'], result.stdout.splitlines())

    def test_modules_together(self):
        self.write('packages/daemon/sub/new')
        self.write('packages/envoy/sub/new')
        head = self.commit()
        self.comparison('source file //packages/daemon/sub:BUILD.bazel\nsource file //packages/envoy/sub:BUILD.bazel\n')
        result = self.select(head, '''source file //packages/daemon/sub:BUILD.bazel
source file //packages/envoy/sub:BUILD.bazel
service_test rule //packages/envoy/sub:smoke
''')
        self.assertEqual(['//packages/daemon:go_vet_darwin', '//packages/daemon:go_vet_e2e',
                          '//packages/envoy/sub:smoke', '//packages/envoy:go_vet_darwin',
                          '//packages/envoy:go_vet_linux'],
                         result.stdout.splitlines())


class NativeVetTest(RequiredFixture):
    def test_native_vets_run_once_per_module_alongside_aggregate_vets(self):
        modules = {
            'tools': 'go1.27.3',
            'scripts/nats-census': 'go1.27.3',
            'scripts/red-at-base': 'go1.27.3',
            'packages/envoy/alerts/check': 'go1.27.3',
            'packages/envoy/infra/frontdoor-tailscale/servetest': 'go1.27.4',
        }
        for module in modules:
            self.write(f'{module}/go.mod')
            self.write(f'{module}/old.go')
        self.base = self.commit()
        for module in modules:
            (self.root / module / 'old.go').unlink()
            self.write(f'{module}/nested/new_test.go')
        self.write('packages/daemon/stockgit/go.mod')
        self.write('packages/daemon/stockgit/main.go')
        self.write('.github/scripts/ci-required.py', 'raise SystemExit(99)')
        head = self.commit()
        rows = 'source file //:BUILD.bazel\nsource file //scripts:BUILD\nsh_test rule //:unit\n'
        self.comparison(rows)
        log = self.stub_go()
        result = self.select(head, rows, mode=('required',))
        self.assertEqual(['//:unit', '//packages/daemon:go_vet_darwin', '//packages/daemon:go_vet_e2e',
                          '//packages/envoy/infra:go_vet_darwin', '//packages/envoy/infra:go_vet_live',
                          '//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux'],
                         result.stdout.splitlines())
        expected = [f'{self.root}/{module} off off {version} {action} -mod=readonly ./...'
                    for module, version in sorted(modules.items()) for action in ('list', 'vet')]
        self.assertEqual(expected, log.read_text().splitlines())
        self.env['GO_FAIL'] = 'vet'
        self.assertIn('go vet failed', self.select(head, rows, fails=True).stderr)

    def test_native_vet_required_even_with_zero_labels(self):
        self.write('scripts/red-at-base/go.mod')
        self.base = self.commit()
        self.write('scripts/red-at-base/verdict/main.go')
        head = self.commit()
        rows = 'source file //scripts:BUILD\n'
        self.comparison(rows)
        log = self.stub_go()
        self.assertEqual('', self.select(head, rows, mode=('larger',)).stdout)
        self.assertFalse(log.exists())
        result = self.select(head, rows, mode=('required',))
        self.assertEqual('', result.stdout)
        self.assertIn('output from list', result.stderr)
        self.assertIn('output from vet', result.stderr)
        self.assertIn('diagnostic from list', result.stderr)
        self.assertIn('diagnostic from vet', result.stderr)
        for failure, error in [('list', 'go list failed'), ('empty', 'no packages'), ('vet', 'go vet failed')]:
            with self.subTest(failure=failure):
                self.env['GO_FAIL'] = failure
                result = self.select(head, rows, fails=True)
                self.assertIn(error, result.stderr)
                self.assertIn('scripts/red-at-base', result.stderr)
                self.assertEqual(failure == 'vet', 'diagnostic from vet' in result.stderr)

    def test_only_a_definite_native_failure_reaches_the_status_pipe(self):
        self.write('scripts/red-at-base/go.mod')
        self.write('scripts/nats-census/go.mod')
        head = self.commit()
        rows = 'source file //scripts:BUILD\n'
        self.comparison(rows)
        self.stub_go()
        for failure in ('list', 'vet', 'empty', 'interrupted', ''):
            with self.subTest(failure=failure):
                reader, writer = os.pipe()
                with os.fdopen(reader, 'rb') as stream:
                    with os.fdopen(writer, 'wb'):
                        self.env.update(GO_FAIL=failure, LEGION_VET_STATUS_FD=str(writer), CHECK_FD=str(writer))
                        result = self.select(head, rows, fails=bool(failure), pass_fds=(writer,))
                    if failure in ('list', 'vet'):
                        self.assertEqual(1, result.returncode)
                        self.assertEqual({'module': 'scripts/nats-census', 'stage': failure, 'exit': 23},
                                         json.loads(stream.readline()))
                    self.assertEqual(b'', stream.read())
        reader, writer = os.pipe()
        os.close(reader)
        with os.fdopen(writer, 'wb'):
            self.env.update(GO_FAIL='vet', LEGION_VET_STATUS_FD=str(writer), CHECK_FD=str(writer))
            result = self.select(head, rows, fails=True, pass_fds=(writer,))
            self.assertEqual(1, result.returncode)
            self.assertIn('go vet failed in scripts/nats-census (exit 23)', result.stderr)
            self.assertIn('Cannot report the failed Go check', result.stderr)
        self.env['LEGION_VET_STATUS_FD'] = '1'
        self.assertIn('separate pipe', self.select(head, rows, fails=True).stderr)

    def test_nested_dependency_module_does_not_select_tools(self):
        self.write('tools/go.mod')
        self.write('tools/pinned/linter/go.mod')
        self.base = self.commit()
        self.write('tools/pinned/linter/go.sum')
        head = self.commit()
        rows = 'source file //:BUILD.bazel\n'
        self.comparison(rows)
        log = self.stub_go()
        self.assertEqual('', self.select(head, rows).stdout)
        self.assertFalse(log.exists())

    def test_removing_a_whole_native_module_runs_no_go(self):
        self.write('tools/go.mod')
        self.write('tools/main.go')
        self.base = self.commit()
        (self.root / 'tools/go.mod').unlink()
        (self.root / 'tools/main.go').unlink()
        head = self.commit()
        rows = 'source file //:BUILD.bazel\n'
        self.comparison(rows)
        log = self.stub_go()
        self.assertIn('Removed Go module: tools', self.select(head, rows).stderr)
        self.assertFalse(log.exists())

    def test_missing_tracked_go_mod_cannot_fall_back_to_another_module(self):
        self.write('tools/go.mod')
        self.write('tools/main.go')
        self.base = self.commit()
        (self.root / 'tools/go.mod').unlink()
        head = self.commit()
        rows = 'source file //:BUILD.bazel\n'
        self.comparison(rows)
        log = self.stub_go()
        self.write('tools/go.mod')
        self.assertIn('regular tracked tools/go.mod', self.select(head, rows, fails=True).stderr)
        self.assertFalse(log.exists())

    def test_native_vet_rejects_a_symlinked_manifest_or_parent(self):
        self.write('scripts/nats-census/go.mod')
        head = self.commit()
        rows = 'source file //scripts:BUILD\n'
        self.comparison(rows)
        log = self.stub_go()
        manifest = self.root / 'scripts/nats-census/go.mod'
        sums = manifest.with_name('go.sum')
        sums.symlink_to('go.mod')
        self.assertIn('Symlink', self.select(head, rows, fails=True).stderr)
        sums.unlink()
        manifest.rename(self.root / 'other')
        self.assertIn('regular tracked', self.select(head, rows, fails=True).stderr)
        manifest.symlink_to('../../other')
        self.assertIn('Symlink', self.select(head, rows, fails=True).stderr)
        manifest.unlink()
        (self.root / 'other').rename(manifest)
        (self.root / 'scripts').rename(self.root / 'elsewhere')
        (self.root / 'scripts').symlink_to('elsewhere')
        self.assertIn('Symlink', self.select(head, rows, fails=True).stderr)
        self.assertFalse(log.exists())

    def test_moving_a_native_module_needs_coverage_at_the_new_path(self):
        self.write('scripts/red-at-base/go.mod')
        self.write('scripts/red-at-base/main.go')
        self.base = self.commit()
        (self.root / 'scripts/red-at-base').rename(self.root / 'scripts/moved')
        head = self.commit()
        rows = 'source file //scripts:BUILD\n'
        self.comparison(rows)
        log = self.stub_go()
        result = self.select(head, rows, fails=True)
        self.assertIn("'scripts/moved' needs vet coverage", result.stderr)
        self.assertFalse(log.exists())
        guard = '//bazel/go:check_go_work_sum'
        result = self.select(head, rows + f'sh_test rule {guard}\n', mode=('larger',))
        self.assertEqual(f'{guard}\n', result.stdout)

    def test_new_nested_module_cannot_hide_existing_sources_from_tools(self):
        self.write('tools/go.mod')
        self.write('tools/cmd/main.go')
        self.base = self.commit()
        self.write('tools/cmd/go.mod')
        head = self.commit()
        rows = 'source file //:BUILD.bazel\n'
        self.comparison(rows)
        log = self.stub_go()
        self.assertIn("'tools/cmd' needs vet coverage", self.select(head, rows, fails=True).stderr)
        self.assertFalse(log.exists())

    def test_empty_diff_runs_no_query(self):
        self.comparison('')
        self.assertEqual('', self.select(self.base).stdout)
        self.assertFalse((self.root / 'query').exists())


class WorkspaceInputsTest(RequiredFixture):
    def test_workspace_inputs_select_only_the_small_guard_outside_changed_packages(self):
        # go.work comes last: once it is deleted, a root go.mod selects the guard of the one module.
        inputs = ('go.work.sum', 'go.mod', 'go.sum', 'other/nested/go.mod', 'other/go.sum',
                  'packages/daemon/docker/worker.Dockerfile', 'go.work')
        self.write('go.work')
        self.base = self.commit()
        guard = '//bazel/go:check_go_work_sum'
        rows = 'source file //:BUILD.bazel\n'
        comparison = self.comparison(rows)
        self.env['WORKSPACE_GUARD_SIZE'] = 'small'
        for path in (*inputs, 'other/go.work', 'other/go.mod.bak', 'other/worker.Dockerfile'):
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
                        expected = [guard] if selected else []
                        if path == 'packages/daemon/docker/worker.Dockerfile' and mode == 'required':
                            expected += ['//packages/daemon:go_vet_darwin', '//packages/daemon:go_vet_e2e']
                        self.assertEqual(expected, result.stdout.splitlines())
                        query = (self.root / 'query').read_text()
                        self.assertEqual(related, guard in query)
                        self.assertIn(f'attr(size, "{size}"', query)
                        self.assertNotIn('//bazel/go:*', query)
                        self.assertNotIn('//...', query)
                    self.git('-C', str(comparison), 'checkout', '-q', '--detach', head)
                    self.base = head


class RootModuleTest(RequiredFixture):
    VETS = ['//packages/daemon:go_vet_darwin', '//packages/daemon:go_vet_e2e',
            '//packages/envoy/infra:go_vet_darwin', '//packages/envoy/infra:go_vet_live',
            '//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux']
    NATIVE = ['scripts/nats-census', 'scripts/nats-census', 'tools', 'tools']
    MODULES = ('packages/daemon', 'packages/envoy', 'packages/envoy/infra', 'scripts/nats-census', 'tools')
    ROWS = 'source file //:BUILD.bazel\n'
    SCRIPTS = 'source file //scripts:BUILD\n'

    def setUp(self):
        super().setUp()
        for module in self.MODULES:
            self.write(f'{module}/go.mod')
            self.write(f'{module}/main.go')
        self.write('go.work')
        for path in ('docs/testdata/one.go', 'scripts/e2e/lib/auth.go',
                     'packages/envoy-client/test/fixtures/ci-report/case.go',
                     'packages/pi-legion/scripts/skill-scenarios/one/main.go'):
            self.write(path)
        self.base = self.commit()
        self.env['WORKSPACE_GUARD_SIZE'] = 'small'

    def fold(self):
        for path in ('go.work', *(f'{module}/go.mod' for module in self.MODULES)):
            (self.root / path).unlink()
        self.write('go.mod')
        self.write('go.sum')

    def folded(self):
        self.fold()
        self.base = self.commit()

    def native_vets(self, log):
        lines = log.read_text().splitlines() if log.exists() else []
        return [line.split(' ')[0].removeprefix(f'{self.root}/') for line in lines]

    def selected(self, head, rows):
        self.comparison(rows)
        log = self.stub_go()
        return self.select(head, rows).stdout.splitlines(), self.native_vets(log)

    def test_the_pull_request_that_folds_the_modules_vets_each_tree(self):
        self.fold()
        self.assertEqual((['//bazel/go:check_go_mod_tidy', *self.VETS], self.NATIVE),
                         self.selected(self.commit(), self.ROWS + self.SCRIPTS))

    def test_a_dependency_change_vets_every_tree_of_the_root_module(self):
        self.folded()
        self.write('go.sum', 'raised')
        self.assertEqual((['//bazel/go:check_go_mod_tidy', *self.VETS], self.NATIVE),
                         self.selected(self.commit(), self.ROWS))

    def test_a_change_vets_only_its_own_tree_of_the_root_module(self):
        self.folded()
        comparison = self.comparison(self.ROWS)
        log = self.stub_go()
        for path, labels, calls in (('tools/main.go', [], ['tools', 'tools']),
                                    ('packages/envoy/main.go', self.VETS[4:], []),
                                    ('scripts/nats-census/main.go', [], ['scripts/nats-census', 'scripts/nats-census']),
                                    ('scripts/e2e/lib/auth.go', [], []),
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

    def refuse_new_modules(self):
        comparison = self.comparison(self.ROWS)
        log = self.stub_go()
        for module, rows in (('scripts', self.SCRIPTS), ('docs', self.ROWS)):
            with self.subTest(module=module):
                self.write(f'{module}/go.mod')
                self.git('add', f'{module}/go.mod')
                self.git('commit', '-qm', 'fixture')
                self.results(rows, path=comparison / 'results')
                result = self.select(self.git('rev-parse', 'HEAD'), rows, fails=True)
                self.assertIn(f'{module!r} needs vet coverage in the base selector first', result.stderr)
                self.assertFalse(log.exists())
            self.git('reset', '-q', '--hard', self.base)

    def test_a_new_module_of_the_workspace_cannot_hide_the_trees_below_it(self):
        self.refuse_new_modules()

    def test_a_new_module_cannot_take_trees_out_of_the_root_module(self):
        self.folded()
        self.refuse_new_modules()

    def test_a_new_go_tree_of_the_root_module_needs_vet_coverage_first(self):
        self.folded()
        self.write('dispatch/main.go')
        head = self.commit()
        self.comparison(self.ROWS)
        log = self.stub_go()
        result = self.select(head, self.ROWS, fails=True)
        self.assertIn('needs vet coverage in the base selector first: dispatch/main.go', result.stderr)
        self.assertFalse(log.exists())


STEP_BAZEL_DIFF = r'''#!/usr/bin/env bash
set -euo pipefail
printf 'bazel-diff %s\n' "$*" >> "$STEP_LOG"
case $1 in
  generate-hashes)
    tree=$(git -C "$3" rev-parse HEAD)
    printf 'hashed %s\n' "$tree" >> "$STEP_LOG"
    if [[ $tree == "${BAZEL_DIFF_FAILS:-none}" ]]; then exit 3; fi
    printf '{"hashes": {}}\n' > "${@: -1}"
    ;;
  get-impacted-targets) printf '%s' "$IMPACTED" > "${@: -1}" ;;
  *) exit 2 ;;
esac
'''

STEP_COMPARISON = r'''
ci_comparison_verify_bazel() { echo verify >> "$STEP_LOG"; }
ci_comparison_traps() { echo traps >> "$STEP_LOG"; }
ci_comparison_matches() { echo matches >> "$STEP_LOG"; return "${COMPARISON_MISMATCH:-0}"; }
ci_comparison_paths() { echo paths >> "$STEP_LOG"; comparison_tree=$RUNNER_TEMP/comparison-tree; }
ci_comparison_clean() { echo clean >> "$STEP_LOG"; }
ci_comparison_close() { echo close >> "$STEP_LOG"; }
ci_comparison_hash() { echo "ci_comparison_hash $*" >> "$STEP_LOG"; printf '{"hashes": {}}\n' > "${@: -1}"; }
'''


class AffectedTargetsStepTest(unittest.TestCase):
    """The bazel-diff branch of "Select affected targets with bazel-diff", run from ci.yaml with a stub bazel-diff
    and stub comparison helpers. Each expectation also holds for the step before ci-affected-targets.sh took its
    calculation (9f34dcd's ci.yaml), so the extraction changes no selection, call or completion marker."""

    FINE = '@go_module_proxy,@go_module_proxy_served,@go_module_proxy_go_licenses,@go_module_proxy_graph'
    SCRATCH = '$RUNNER_TEMP/bazel-diff.X'
    IMPACTED = '//pkg:x_test\n@@//pkg:lib\n'

    def setUp(self):
        work = Path(self.enterContext(tempfile.TemporaryDirectory())).resolve()
        self.root, self.runner, self.tools = work / 'repo', work / 'runner', work / 'bin'
        for directory in (self.root, self.runner, self.tools):
            directory.mkdir()
        (self.tools / 'bazel-diff').write_text(STEP_BAZEL_DIFF)
        (self.tools / 'bazel-diff').chmod(0o755)
        (self.runner / 'main-comparison.sh').write_text(STEP_COMPARISON)
        self.log = work / 'log'
        self.env = {name: value for name, value in os.environ.items()
                    if not name.startswith(('GITHUB_', 'LEGION_', 'RUNNER_', 'BAZEL', 'TESTED_')) and name != 'PWD'}
        self.env.update(GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull, STEP_LOG=str(self.log),
                        PATH=f'{self.tools}:{os.environ["PATH"]}', RUNNER_TEMP=str(self.runner),
                        GITHUB_WORKSPACE=str(self.root), GITHUB_ENV=str(self.runner / 'env'),
                        BAZEL=str(self.tools / 'bazel'), IMPACTED=self.IMPACTED)
        self.git('init', '-q')
        self.git('config', 'user.email', 'test@example.com')
        self.git('config', 'user.name', 'test')
        self.write('.bazelversion', '8.0.0\n')
        self.write('MODULE.bazel', 'module(name = "fixture")\n')
        self.write('.bazelrc', 'test --run_under=//tools:runner\n')
        for path in ('BUILD.bazel', 'pkg/BUILD.bazel', 'tools/BUILD.bazel'):
            self.write(path)
        self.write('pkg/x.go', 'package x\n')
        for name in ('ci-selection-inputs.py', 'ci-affected-targets.sh'):
            self.write(f'.github/scripts/{name}', SCRIPT.with_name(name).read_text())
        self.write('.github/scripts/ci-comparison.sh', STEP_COMPARISON)
        self.base = self.commit()
        steps = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']['ci']['steps']
        self.step, = [step['run'] for step in steps if step.get('id') == 'affected']

    def write(self, path, data=''):
        (self.root / path).parent.mkdir(parents=True, exist_ok=True)
        (self.root / path).write_text(data)

    def git(self, *args):
        return subprocess.check_output(['git', *args], env=self.env, cwd=self.root, text=True).strip()

    def commit(self):
        self.git('add', '-A')
        self.git('commit', '-qm', 'fixture')
        return self.git('rev-parse', 'HEAD')

    def change(self, path, data):
        self.write(path, data)
        return self.commit()

    def run_step(self, head, **given):
        (self.runner / 'env').write_text('')
        self.log.write_text('')
        (self.runner / 'affected-targets.txt').unlink(missing_ok=True)
        result = subprocess.run(['bash', '-c', self.step], cwd=self.root, text=True, capture_output=True,
                                env=self.env | dict(LEGION_BASE_SHA=self.base, TESTED_SHA=head) | given)
        log = self.log.read_text()
        for path, name in ((self.runner, '$RUNNER_TEMP'), (self.tools, '$TOOLS'), (self.root, '$ROOT'),
                           (self.base, 'BASE'), (head, 'HEAD')):
            log = log.replace(str(path), name)
        log = re.sub(r'bazel-diff\.[A-Za-z0-9]{8}', 'bazel-diff.X', log)
        selected = self.runner / 'affected-targets.txt'
        return result, log.splitlines(), selected.read_text() if selected.exists() else None

    def marker(self, head):
        return f'LEGION_SELECTION_COMPLETE={head}\n'

    def base_hashes(self, command='bazel-diff', tree=None):
        tree = tree or f'{self.SCRATCH}/base'
        call = (f'{command} generate-hashes --workspacePath {tree} --bazelPath $TOOLS/bazel '
                f'--bazelStartupOptions=--batch --bazelStartupOptions=--output_base={self.SCRATCH}/base-output '
                f'--fineGrainedHashExternalRepos={{fine}} --bazelCommandOptions=--config=ci --partialGraph '
                f'{self.SCRATCH}/base.json')
        return [call] + (['hashed BASE'] if command == 'bazel-diff' else [])

    def head_hashes(self):
        return [f'bazel-diff generate-hashes --workspacePath $ROOT --bazelPath $TOOLS/bazel '
                f'--fineGrainedHashExternalRepos={{fine}} --bazelCommandOptions=--config=ci --partialGraph '
                f'--baseHashes {self.SCRATCH}/base.json --partialGraphRebuildPattern go.mod,go.sum,go.work.sum '
                f'{self.SCRATCH}/head.json', 'hashed HEAD',
                f'bazel-diff get-impacted-targets --startingHashes {self.SCRATCH}/base.json '
                f'--finalHashes {self.SCRATCH}/head.json --targetType Rule --output $RUNNER_TEMP/affected-targets.txt']

    def calls(self, *lines, fine=FINE):
        return [line.format(fine=fine) for line in lines]

    def assert_selected(self, result, selected, expected, message):
        self.assertEqual(0, result.returncode, result.stdout + result.stderr)
        self.assertEqual(expected, selected)
        self.assertIn(message, result.stdout)
        self.assertIn(f'Selected {len(expected.splitlines())} affected target patterns.', result.stdout)
        self.assertEqual(self.git('worktree', 'list', '--porcelain').count('worktree '), 1)

    def test_both_workflows_hold_the_same_step(self):
        steps = yaml.safe_load((WORKFLOWS / 'main-cache.yaml').read_text())['jobs']['select']['steps']
        self.assertEqual([self.step], [step['run'] for step in steps if step.get('id') == 'affected'])

    def test_a_change_takes_bazel_diffs_affected_rules(self):
        head = self.change('pkg/x.go', 'package x // changed\n')
        result, log, selected = self.run_step(head)
        self.assert_selected(result, selected, self.IMPACTED, '')
        self.assertEqual(self.calls(*self.base_hashes(), *self.head_hashes()), log)
        self.assertEqual(self.marker(head), (self.runner / 'env').read_text())

    def test_release_modules_hash_fine_grained_only_where_both_commits_declare_them(self):
        declared = 'module(name = "fixture")\n# name = "legion_release_modules"\n'
        head = self.change('MODULE.bazel', declared)
        result, log, selected = self.run_step(head)
        self.assert_selected(result, selected, self.IMPACTED, '')
        self.assertEqual(self.calls(*self.base_hashes(), *self.head_hashes()), log)
        self.base = head
        head = self.change('pkg/x.go', 'package x // changed\n')
        result, log, selected = self.run_step(head)
        self.assert_selected(result, selected, self.IMPACTED, '')
        fine = self.FINE + ',@legion_release_modules'
        self.assertEqual(self.calls(*self.base_hashes(), *self.head_hashes(), fine=fine), log)

    def test_an_affected_run_under_program_selects_every_target(self):
        head = self.change('pkg/x.go', 'package x // changed\n')
        result, log, selected = self.run_step(head, IMPACTED='//pkg:x_test\n@@//tools:runner\n')
        self.assert_selected(result, selected, '//...\n',
                             'The --run_under program changed (//tools:runner); select all targets.')
        self.assertEqual(self.calls(*self.base_hashes(), *self.head_hashes()), log)
        result, log, selected = self.run_step(head, IMPACTED='//tools:runner_lib\n')
        self.assert_selected(result, selected, '//tools:runner_lib\n', '')

    def test_a_run_under_program_that_cannot_be_resolved_selects_every_target(self):
        self.base = self.change('.bazelrc', 'test --run_under=@runner//:run\n')
        head = self.change('pkg/x.go', 'package x // changed\n')
        result, log, selected = self.run_step(head)
        self.assert_selected(result, selected, '//...\n', 'Cannot resolve the --run_under program; select all targets.')
        self.assertEqual(self.calls(*self.base_hashes(), *self.head_hashes()), log)

    def test_what_bazel_diff_cannot_compare_selects_every_target_without_it(self):
        cases = [
            ('a run with no passed comparison base', 'pkg/x.go', 'package x // changed\n',
             {'LEGION_SELECT_ALL': 'none passed'},
             'No comparison base whose run passed (none passed); select all targets.'),
            ('another Bazel', '.bazelversion', '8.1.0\n', {},
             'Bazel-diff cannot compare these workspaces with the same Bazel; select all targets.'),
            ('a shared input', '.bazelrc', 'test --run_under=//tools:runner\n# changed\n', {},
             'A shared input of every target changed (.bazelrc); select all targets.'),
            ('a shared configuration that cannot be read', 'MODULE.bazel', 'module((\n', {},
             'Cannot follow the shared Bazel configuration; select all targets.'),
        ]
        for name, path, data, given, message in cases:
            with self.subTest(name):
                self.git('reset', '-q', '--hard', self.base)
                head = self.change(path, data)
                result, log, selected = self.run_step(head, **given)
                self.assert_selected(result, selected, '//...\n', message)
                self.assertEqual([], log)
                self.assertEqual(self.marker(head), (self.runner / 'env').read_text())

    def test_a_base_without_a_module_selects_every_target(self):
        self.git('rm', '-q', 'MODULE.bazel')
        self.base = self.commit()
        head = self.change('MODULE.bazel', 'module(name = "fixture")\n')
        result, log, selected = self.run_step(head)
        self.assert_selected(result, selected, '//...\n',
                             'Bazel-diff cannot compare these workspaces with the same Bazel; select all targets.')
        self.assertEqual([], log)

    def test_a_failed_hash_fails_the_step_and_removes_the_base_worktree(self):
        head = self.change('pkg/x.go', 'package x // changed\n')
        for side, commit in (('base', self.base), ('head', head)):
            with self.subTest(side):
                result, log, _ = self.run_step(head, BAZEL_DIFF_FAILS=commit)
                self.assertEqual(3, result.returncode, result.stdout + result.stderr)
                self.assertEqual('', (self.runner / 'env').read_text())
                self.assertEqual(self.git('worktree', 'list', '--porcelain').count('worktree '), 1)
                self.assertEqual(f'hashed {side.upper()}', log[-1])

    def comparison(self, **given):
        state = self.runner / 'comparison'
        state.mkdir(exist_ok=True)
        (state / 'rules').write_text('//pkg:x_test\n')
        return dict(LEGION_CI_COMPARISON=str(state), **given)

    def test_main_cache_hashes_the_base_with_the_warm_comparison_and_marks_after_release(self):
        head = self.change('pkg/x.go', 'package x // changed\n')
        result, log, selected = self.run_step(head, **self.comparison(LEGION_MAIN_COMPARISON='true'))
        self.assertEqual(0, result.returncode, result.stdout + result.stderr)
        self.assertEqual(self.IMPACTED, selected)
        warm = self.base_hashes('ci_comparison_hash', '$RUNNER_TEMP/comparison-tree')
        self.assertEqual(self.calls('traps', 'verify', 'matches', 'paths', 'clean', 'verify', *warm,
                                    'verify', *self.head_hashes(), 'close'), log)
        self.assertEqual('', (self.runner / 'env').read_text())

    def test_main_cache_hashes_the_base_in_batch_mode_when_the_comparison_declines(self):
        head = self.change('pkg/x.go', 'package x // changed\n')
        result, log, selected = self.run_step(head, **self.comparison(LEGION_MAIN_COMPARISON='true',
                                                                       COMPARISON_MISMATCH='1'))
        self.assert_selected(result, selected, self.IMPACTED, '')
        self.assertEqual(self.calls('traps', 'verify', 'matches', 'close', 'verify', *self.base_hashes(),
                                    'verify', *self.head_hashes(), 'close'), log)
        self.assertEqual('', (self.runner / 'env').read_text())

    def test_a_pull_request_comparison_hashes_the_base_warm_and_marks_its_selection(self):
        head = self.change('pkg/x.go', 'package x // changed\n')
        result, log, selected = self.run_step(head, **self.comparison())
        self.assert_selected(result, selected, self.IMPACTED, '')
        warm = self.base_hashes('ci_comparison_hash', '$RUNNER_TEMP/comparison-tree')
        self.assertEqual(self.calls('traps', 'matches', 'paths', 'clean', *warm, *self.head_hashes(), 'close'), log)
        self.assertEqual(self.marker(head), (self.runner / 'env').read_text())

    def test_a_trusted_checkout_without_the_helper_selects_every_target(self):
        head = self.change('pkg/x.go', 'package x // changed\n')
        trusted = self.runner / 'trusted'
        trusted.mkdir()
        result, log, selected = self.run_step(head, GITHUB_WORKSPACE=str(trusted))
        self.assert_selected(result, selected, '//...\n',
                             'The trusted checkout has no ci-affected-targets.sh; select all targets.')
        self.assertEqual([], log)
        self.assertEqual(self.marker(head), (self.runner / 'env').read_text())


class QueryFileFixture(RequiredFixture):
    """A stub Bazel that takes its query from --query_file, logs each call, and answers from
    QUERY_ROWS/<side>-<kind>.jsonl: the side is base where it runs in GITHUB_WORKSPACE, and the kind is rdeps,
    all (a //... pool) or set."""

    def setUp(self):
        super().setUp()
        tools = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.rows_dir, self.query_log = tools / 'rows', tools / 'queries.jsonl'
        self.rows_dir.mkdir()
        (tools / 'bazel.py').write_text(r'''import json, os, sys
from pathlib import Path
args = sys.argv[1:]
files = [arg.removeprefix('--query_file=') for arg in args if arg.startswith('--query_file=')]
query = Path(files[0]).read_text() if len(files) == 1 else None
workspace = os.environ.get('GITHUB_WORKSPACE')
side = 'base' if workspace and Path.cwd() == Path(workspace).resolve() else 'head'
with open(os.environ['QUERY_LOG'], 'a') as log:
    log.write(json.dumps({'side': side, 'args': args, 'query': query}) + '\n')
if args[:1] != ['query'] or query is None:
    sys.exit(2)
kind = 'rdeps' if 'rdeps(' in query else 'all' if '//...' in query else 'set'
rows = Path(os.environ['QUERY_ROWS'], f'{side}-{kind}.jsonl')
sys.stdout.write(rows.read_text() + '\n' if rows.exists() else '')
sys.exit(int(os.environ.get('QUERY_STATUS', '0')))
''')
        (tools / 'bazel').write_text('#!/bin/sh\nexec "$STUB_PYTHON" -I "$0.py" "$@"\n')
        (tools / 'bazel').chmod(0o755)
        self.env.update(BAZEL=str(tools / 'bazel'), LEGION_TARGET_BAZEL=str(tools / 'bazel'),
                        STUB_PYTHON=sys.executable, QUERY_LOG=str(self.query_log), QUERY_ROWS=str(self.rows_dir))

    def rows(self, name, text, tags=None):
        self.results(text, tags, path=self.rows_dir / f'{name}.jsonl')

    def queries(self):
        if not self.query_log.exists():
            return []
        calls = [json.loads(line) for line in self.query_log.read_text().splitlines()]
        for call in calls:
            self.assertEqual(1, sum(arg.startswith('--query_file=') for arg in call['args']), call)
            self.assertTrue(all(len(arg) < 4096 for arg in call['args']), call)
            self.assertIn('--nokeep_going', call['args'])
        return [(call['side'], call['query']) for call in calls]

    def required(self, *args, fails=False, **given):
        result = subprocess.run([sys.executable, '-I', self.root / '.github/scripts/ci-required.py', *args],
                                env=self.env | given, cwd=self.root, capture_output=True, text=True)
        if fails:
            self.assertNotEqual(0, result.returncode, result)
            self.assertEqual('', result.stdout)
        else:
            self.assertEqual(0, result.returncode, result.stderr)
        return result


class AffectedLargerTest(QueryFileFixture):
    LARGER = 'attr(size, "^(medium|large|enormous)$", kind(".*_test rule$", {}))\n'

    def affected(self, *lines):
        path = self.rows_dir.parent / 'affected.txt'
        path.write_text(''.join(line + '\n' for line in lines))
        return path

    def test_the_larger_tests_of_the_main_repository_rules(self):
        path = self.affected('//pkg:big_test', '@//pkg:lib', '@@//other:huge_test', '@@//other:manual_test',
                             '@rules_go//go:tool', '@@rules_go+//go/private:x')
        self.rows('head-set', 'go_test rule //pkg:big_test\nsh_test rule @@//other:huge_test\n'
                              'sh_test rule //other:manual_test', {'//other:manual_test': ['manual']})
        result = self.required('affected-larger', path)
        self.assertEqual(['//other:huge_test', '//pkg:big_test'], result.stdout.splitlines())
        pool = 'set("//other:huge_test" "//other:manual_test" "//pkg:big_test" "//pkg:lib")'
        self.assertEqual([('head', self.LARGER.format(pool))], self.queries())
        self.assertIn('Affected larger: 2 targets', result.stderr)

    def test_every_target_takes_every_larger_test(self):
        self.rows('head-all', 'go_test rule //pkg:big_test\nsh_test rule //far:far_test')
        result = self.required('affected-larger', self.affected('//...'))
        self.assertEqual(['//far:far_test', '//pkg:big_test'], result.stdout.splitlines())
        self.assertEqual([('head', self.LARGER.format('//...'))], self.queries())

    def test_no_main_repository_rule_queries_nothing(self):
        for lines in ((), ('@rules_go//go:tool',)):
            with self.subTest(lines=lines):
                self.assertEqual('', self.required('affected-larger', self.affected(*lines)).stdout)
        self.assertEqual([], self.queries())

    def test_a_label_that_cannot_be_queried_fails(self):
        for line in ('//pkg:bad target', 'pkg:x', '//pkg/...', '//pkg', '', '@//pkg:x y', '//pkg:x"y', '@ext//:a b'):
            with self.subTest(line=line):
                result = self.required('affected-larger', self.affected('//pkg:ok_test', line), fails=True)
                self.assertIn('Cannot query the affected target', result.stderr)
        self.assertEqual([], self.queries())

    def test_a_failed_query_or_an_unexpected_result_fails(self):
        path = self.affected('//pkg:big_test')
        self.rows('head-set', 'go_test rule //pkg:big_test')
        self.required('affected-larger', path, fails=True, QUERY_STATUS='1')
        for rows in ('go_test rule //pkg:other_test', 'go_library rule //pkg:big_test', 'go_test rule @ext//pkg:big_test'):
            with self.subTest(rows=rows):
                self.rows('head-set', rows)
                result = self.required('affected-larger', path, fails=True)
                self.assertIn('Unexpected Bazel result', result.stderr)

    def test_a_selection_longer_than_one_argument_goes_through_the_query_file(self):
        labels = [f'//packages/generated/package_{n:05d}/with/a/long/path:target_number_{n:05d}_test' for n in range(3000)]
        self.rows('head-set', f'go_test rule {labels[0]}\ngo_test rule {labels[1]}')
        result = self.required('affected-larger', self.affected(*labels))
        self.assertEqual(labels[:2], result.stdout.splitlines())
        (side, query), = self.queries()
        self.assertGreater(len(query.encode()), 128 * 1024)


class RequiredDependantsTest(QueryFileFixture):
    SMALL = 'attr(size, "^small$", kind(".*_test rule$", {}))\n'

    def library(self):
        self.write('lib/BUILD.bazel')
        self.write('lib/lib.go', 'package lib\n')
        self.write('app/BUILD.bazel')
        self.base = self.commit()
        self.write('lib/lib.go', 'package lib // changed\n')
        return self.commit()

    def test_dependants_are_the_small_tests_whose_graph_reaches_a_changed_package(self):
        head = self.library()
        self.rows('head-rdeps', 'go_test rule //lib:lib_test\nsh_test rule //app:typecheck\n'
                                'go_test rule @@//app/deep:deep_test\nsh_test rule //app:manual_test\n'
                                'sh_test rule //app:tagged_test\nsh_test rule //scripts:known_failure',
                  {'//app:manual_test': ['manual'], '//app:tagged_test': ['manual-review']})
        result = self.required('dependants', self.base, head)
        self.assertEqual(['//app/deep:deep_test', '//app:tagged_test', '//app:typecheck', '//lib:lib_test'],
                         result.stdout.splitlines())
        self.assertEqual([('head', self.SMALL.format('rdeps(//..., set("//lib:*"))'))], self.queries())
        self.assertIn('Omitted from required check (fails on main): //scripts:known_failure', result.stderr)
        self.assertIn('Dependants: 4 targets', result.stderr)

    def test_the_dependants_of_a_deleted_package_come_from_the_base_and_must_still_resolve(self):
        for path in ('gone/BUILD.bazel', 'gone/x.go', 'dead/BUILD.bazel', 'app/BUILD.bazel'):
            self.write(path)
        self.base = self.commit()
        self.git('rm', '-rq', 'gone', 'dead')
        head = self.commit()
        workspace = self.root / 'base'
        self.git('worktree', 'add', '-q', '--detach', str(workspace), self.base)
        self.env['GITHUB_WORKSPACE'] = str(workspace)
        self.rows('head-rdeps', 'sh_test rule //:root_test')
        self.rows('base-rdeps', 'go_test rule //app:app_test\ngo_test rule //app:removed_test\n'
                                'go_test rule //dead:dead_test\ngo_test rule //app:base_manual_test',
                  {'//app:base_manual_test': ['manual']})
        self.rows('head-set', 'go_test rule //app:app_test\ngo_test rule //app:other_test')
        result = self.required('dependants', self.base, head)
        self.assertEqual(['//:root_test', '//app:app_test'], result.stdout.splitlines())
        self.assertEqual([('head', self.SMALL.format('rdeps(//..., set("//:*"))')),
                          ('base', self.SMALL.format('rdeps(//..., set("//dead:*" "//gone:*"))')),
                          ('head', self.SMALL.format('set("//app:*")'))], self.queries())
        self.query_log.unlink()
        for workspace in (None, self.root):
            with self.subTest(workspace=workspace):
                if workspace is None:
                    self.env.pop('GITHUB_WORKSPACE')
                else:
                    self.env['GITHUB_WORKSPACE'] = str(workspace)
                result = self.required('dependants', self.base, head, fails=True)
                self.assertIn('GITHUB_WORKSPACE does not match the comparison base', result.stderr)

    def test_a_failed_query_or_an_unexpected_result_fails(self):
        head = self.library()
        self.rows('head-rdeps', 'go_test rule //lib:lib_test')
        self.required('dependants', self.base, head, fails=True, QUERY_STATUS='1')
        for rows in ('go_library rule //lib:lib', 'go_test rule @@other//lib:lib_test', 'source file //lib:lib.go'):
            with self.subTest(rows=rows):
                self.rows('head-rdeps', rows)
                result = self.required('dependants', self.base, head, fails=True)
                self.assertIn('Unexpected Bazel result', result.stderr)

    def test_a_change_that_no_package_owns_queries_nothing(self):
        self.write('packages/envoy/BUILD.bazel')
        self.base = self.commit()
        self.write('packages/envoy/.changes/unreleased/entry.yaml', 'kind: fix\n')
        result = self.required('dependants', self.base, self.commit())
        self.assertEqual('', result.stdout)
        self.assertEqual([], self.queries())

    def test_dependants_need_the_tested_checkout_and_two_commits(self):
        head = self.library()
        self.required('dependants', self.base, 'HEAD', fails=True)
        self.required('dependants', head, self.base, fails=True)
        self.assertEqual([], self.queries())


class SelectionGuardTest(RequiredFixture):
    def test_larger_tests_have_no_vets_or_omissions(self):
        self.write('packages/envoy/internal/dispatch/api/BUILD.bazel')
        result = self.select(self.commit(), '''source file //:BUILD.bazel
source file //packages/envoy/internal/dispatch/api:BUILD.bazel
go_test rule //packages/envoy/internal/dispatch/api:api_test_shard_44
go_test rule //packages/envoy/internal/dispatch/api:api_alone_test
''', mode=('larger',))
        self.assertEqual(['//packages/envoy/internal/dispatch/api:api_alone_test',
                          '//packages/envoy/internal/dispatch/api:api_test_shard_44'], result.stdout.splitlines())
        self.assertNotIn('Omitted', result.stderr)
        self.assertIn('attr(size, "^(medium|large|enormous)$"', (self.root / 'query').read_text())
        self.select(self.git('rev-parse', 'HEAD'), mode=('unknown',), fails=True)

    def test_changed_boundary_keeps_a_surviving_old_package(self):
        self.write('pkg/promoted/old')
        self.base = self.commit()
        self.write('pkg/promoted/BUILD.bazel')
        head = self.commit()
        self.comparison('source file //pkg:BUILD.bazel\n')
        result = self.select(head, '''source file //pkg:BUILD.bazel
source file //pkg/promoted:BUILD.bazel
sh_test rule //pkg:parent
sh_test rule //pkg/promoted:child
''')
        self.assertEqual(['//pkg/promoted:child', '//pkg:parent'], result.stdout.splitlines())

    def test_only_the_exact_manual_tag_excludes_a_test(self):
        self.write('pkg/new')
        head = self.commit()
        self.comparison('source file //pkg:BUILD.bazel\n')
        result = self.select(head, '''source file //pkg:BUILD.bazel
sh_test rule //pkg:manual
sh_test rule //pkg:similar
''', tags={'//pkg:manual': ['cpu:2', 'manual'], '//pkg:similar': ['[manual]']})
        self.assertEqual(['//pkg:similar'], result.stdout.splitlines())

    def test_required_rejects_medium_manual_and_both(self):
        self.write('pkg/BUILD.bazel', 'changed')
        head = self.commit()
        build = 'source file //pkg:BUILD.bazel\n'
        rows = build + 'sh_test rule //pkg:unit\n'
        workspace = self.comparison(rows)
        for size, manual in [('medium', False), ('small', True), ('medium', True)]:
            with self.subTest(size=size, manual=manual):
                tags = {'//pkg:unit': ['manual'] if manual else []}
                self.results(rows, tags, path='present')
                result = self.select(head, rows if size == 'small' else build, tags=tags, fails=True)
                self.assertIn('//pkg:unit', result.stderr)
                self.assertIn('separately on main', result.stderr)
                self.assertIn('another label', result.stderr)
        self.assertIn('attr(size, "^small$"', (workspace / 'query').read_text())
        self.assertNotIn('attr(size,', (self.root / 'query').read_text())

    def test_removed_renamed_and_moved_tests_are_reported_not_blocked(self):
        self.write('pkg/BUILD.bazel', 'changed')
        (self.root / 'pkg/nested').rename(self.root / 'pkg/new')
        head = self.commit()
        build = 'source file //pkg:BUILD.bazel\n'
        workspace = self.comparison(build + '''source file //pkg/nested:BUILD
sh_test rule //pkg:deleted
sh_test rule //pkg:old_name
sh_test rule //pkg/nested:moved
''')
        self.results(build + 'sh_test rule //pkg:new_name\n', path='present')
        result = self.select(head, build + '''source file //pkg/new:BUILD
sh_test rule //pkg:new_name
sh_test rule //pkg/new:moved
''')
        self.assertEqual(['//pkg/new:moved', '//pkg:new_name'], result.stdout.splitlines())
        for label in ('//pkg:deleted', '//pkg:old_name', '//pkg/nested:moved'):
            self.assertIn(f'Removed or renamed required test: {label}\n', result.stderr)
        self.assertIn('set(//pkg:* //pkg/nested:*)', (workspace / 'query').read_text())
        self.assertIn('set(//pkg:*)', (self.root / 'query').read_text())

    def test_known_failure_and_previously_manual_tests_are_not_protected(self):
        self.write('scripts/BUILD', 'changed')
        head = self.commit()
        build = 'source file //scripts:BUILD\n'
        rows = build + 'sh_test rule //scripts:known_failure\nsh_test rule //scripts:manual\n'
        tags = {'//scripts:manual': ['manual']}
        self.comparison(rows, tags)
        result = self.select(head, rows, tags=tags)
        self.assertEqual('', result.stdout)
        self.assertIn('fails on main): //scripts:known_failure\n', result.stderr)
        self.assertEqual('', self.select(head, build).stdout)

    def test_only_the_base_can_grant_an_exact_label_exception(self):
        path = '.github/scripts/ci-required.py'
        script = SCRIPT.read_text()
        self.write(path, script.replace('DEMOTION_EXCEPTIONS = ', "DEMOTION_EXCEPTIONS = {'//:unit'} | "))
        self.base = self.commit()
        self.write(path, script.replace('DEMOTION_EXCEPTIONS = ', "DEMOTION_EXCEPTIONS = {'//:unit_extra'} | "))
        head = self.commit()
        build = 'source file //:BUILD.bazel\n'
        rows = build + 'sh_test rule //:unit\nsh_test rule //:unit_extra\n'
        self.comparison(rows)
        self.assertEqual('//:unit\n//:unit_extra\n', self.select(head, rows).stdout)
        self.results(rows, path='present')
        result = self.select(head, build + 'sh_test rule //:unit_extra\n')
        self.assertEqual('//:unit_extra\n', result.stdout)
        self.assertIn('Approved change to required test: //:unit\n', result.stderr)
        result = self.select(head, build, fails=True)
        self.assertIn('//:unit_extra', result.stderr)
        self.assertNotIn('no longer small and nonmanual: //:unit\n', result.stderr)

    def test_bad_base_or_incomplete_query_cannot_pass(self):
        self.write('pkg/new')
        head = self.commit()
        build = 'source file //pkg:BUILD.bazel\n'
        self.assertIn('GITHUB_WORKSPACE', self.select(head, build, fails=True).stderr)
        workspace = self.comparison('')
        self.assertIn('did not enumerate', self.select(head, build, fails=True).stderr)
        self.results(build + 'sh_test rule //pkg:unit\n', path=workspace / 'results')
        self.results('', path='present')
        self.assertIn('did not enumerate', self.select(head, build, fails=True).stderr)
        self.env['LEGION_TARGET_BAZEL'] = '/bin/false'
        self.assertIn('non-zero exit', self.select(head, build, fails=True).stderr)
        self.git('-C', str(workspace), 'checkout', '-q', '--detach', head)
        self.assertIn('does not match the comparison base', self.select(head, build, fails=True).stderr)
        self.assertEqual('', self.select(head, build, mode=('larger',)).stdout)

    def test_incomplete_or_unexpected_query_cannot_pass(self):
        self.write('pkg/new')
        head = self.commit()
        build = 'source file //pkg:BUILD.bazel\n'
        self.comparison(build)
        for rows in ('', 'sh_test rule //pkg:one\n', build + 'sh_test rule //bad:two\n',
                     build + 'sh_test rule //pkg:*\n', build + 'other rule //pkg:wrong\n'):
            self.select(head, rows, fails=True)
        self.env['STATUS'] = '7'
        self.select(head, build + 'sh_test rule //pkg:one\n', fails=True)
        self.select(self.base, fails=True)

    def test_untrusted_package_name_or_build_file_never_reaches_query(self):
        self.write('pkg/bad) union set(//other/BUILD')
        self.select(self.commit(), fails=True)
        self.assertFalse((self.root / 'query').exists())
        (self.root / 'pkg/bad) union set(//other/BUILD').unlink()
        (self.root / 'pkg/BUILD.bazel').unlink()
        (self.root / 'pkg/BUILD.bazel').symlink_to('../BUILD.bazel')
        self.select(self.commit(), fails=True)
        self.assertFalse((self.root / 'query').exists())

    def test_package_parts_are_only_for_ready_prs_and_ci_judges_cancelled_helpers(self):
        jobs = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']
        self.assertEqual({'ci', 'prepare-packages', 'package-part'}, set(jobs))
        prepare, worker, ci = (jobs[name] for name in ('prepare-packages', 'package-part', 'ci'))
        self.assertEqual("github.event_name == 'pull_request' && !github.event.pull_request.draft && "
                         "(!inputs.selection || inputs.selection == 'required' || "
                         "inputs.selection == 'larger' && inputs.build-service)",
                         prepare['if'])
        tested, merge, helpers, bazel, plan = prepare['steps']
        for selection, directory, sparse in [('required', 'source', '.github/scripts'), (None, 'source', '.github/scripts'),
                                             ('larger', '.', '')]:
            context = {'inputs': {'selection': selection}}
            self.assertEqual(directory, github_value(tested['with']['path'], context))
            self.assertEqual(directory, github_value(prepare['defaults']['run']['working-directory'], context))
            self.assertEqual(sparse, github_value(tested['with']['sparse-checkout'], context))
        self.assertEqual(2, tested['with']['fetch-depth'])
        self.assertEqual('merge', merge['id'])
        self.assertEqual('python3 -I .github/scripts/ci-merge.py choose', merge['run'])
        self.assertEqual("steps.merge.outputs.helper_ref != ''", helpers['if'])
        self.assertEqual('${{ steps.merge.outputs.helper_ref }}', helpers['with']['ref'])
        self.assertEqual('helpers', helpers['with']['path'])
        self.assertEqual('.github/scripts', helpers['with']['sparse-checkout'])
        for checkout in (tested, helpers):
            self.assertIs(checkout['with']['persist-credentials'], False)
        self.assertEqual("inputs.selection == 'larger'", bazel['if'])
        self.assertEqual('./.github/actions/setup-bazel', bazel['uses'])
        for step in (merge, plan):
            self.assertNotIn('working-directory', step)
        self.assertEqual(helpers['with']['ref'], plan['env']['HELPER_REF'])
        self.assertEqual('1', plan['env']['GIT_NO_LAZY_FETCH'])
        self.assertEqual("${{ secrets.BUILD_SERVICE != '' }}", plan['env']['LEGION_BUILD_SERVICE'])
        # The planner runs code from the merge and signs in nowhere, so it holds no OIDC token.
        self.assertEqual({'contents': 'read'}, prepare['permissions'])
        self.assertIn('cat-file blob "$BASE:.github/$helper"', plan['run'])
        self.assertIn('python3 -I "$trusted/scripts/ci-package-parts.py" plan "$BASE" "$MERGE"', plan['run'])
        self.assertIn('python3 -I "$trusted/scripts/ci-required.py" "$BASE" "$MERGE" larger', plan['run'])
        chosen = {name: f'${{{{ steps.merge.outputs.{name} }}}}' for name in ('merge', 'base')}
        self.assertEqual({'BASE': chosen['base'], 'MERGE': chosen['merge']},
                         {name: plan['env'][name] for name in ('BASE', 'MERGE')})
        self.assertEqual({'parts': '${{ steps.plan.outputs.parts }}',
                          'build_service': '${{ steps.plan.outputs.build_service }}',
                          'selection_sha256': '${{ steps.plan.outputs.selection_sha256 }}'} | chosen, prepare['outputs'])
        for job in (ci, worker):
            self.assertEqual("${{ needs.prepare-packages.outputs.build_service || 'false' }}",
                             job['env']['LEGION_BUILD_SERVICE'])
            self.assertEqual('${{ needs.prepare-packages.outputs.selection_sha256 }}', job['env']['LEGION_SELECTION_SHA256'])
        base_step, = [step for step in ci['steps'] if step.get('name') == 'Find the comparison base']
        self.assertEqual({'CI_MERGE': '${{ needs.prepare-packages.outputs.merge }}',
                          'CI_MERGE_BASE': '${{ needs.prepare-packages.outputs.base }}'},
                         {name: base_step['env'][name] for name in ('CI_MERGE', 'CI_MERGE_BASE')})
        self.assertIn('pair=$(python3 -I .github/scripts/ci-merge.py checkout)', base_step['run'])
        self.assertEqual('prepare-packages', worker['needs'])
        self.assertEqual("github.event_name == 'pull_request' && needs.prepare-packages.outputs.parts != ''", worker['if'])
        self.assertEqual({'fail-fast': False, 'matrix': {'part': '${{ fromJSON(needs.prepare-packages.outputs.parts) }}'}},
                         worker['strategy'])
        self.assertEqual(['prepare-packages', 'package-part'], ci['needs'])
        self.assertEqual("(!cancelled() || needs.prepare-packages.result == 'cancelled' || "
                         "needs.package-part.result == 'cancelled') && "
                         "(github.event_name == 'push' || github.event_name == 'pull_request' && "
                         "!github.event.pull_request.draft)", ci['if'])
        self.assertEqual(worker['steps'], ci['steps'])
        self.assertEqual(worker['defaults'], ci['defaults'])
        self.assertEqual(worker['timeout-minutes'], ci['timeout-minutes'])
        for selection, tests in [(None, 'required'), ('required', 'required'), ('larger', 'larger')]:
            self.assertEqual(tests, github_value(worker['env']['LEGION_PACKAGE_TESTS'], {'inputs': {'selection': selection}}))
        self.assertEqual('${{ matrix.part }}', worker['env']['LEGION_PACKAGE_PART'])
        self.assertEqual('-part-${{ github.run_attempt }}-${{ matrix.part }}', worker['env']['LEGION_REPORT_SUFFIX'])
        for job in (ci, worker):
            self.assertNotIn('continue-on-error', job)
            self.assertEqual('${{ needs.prepare-packages.outputs.parts }}', job['env']['LEGION_PACKAGE_PARTS'])
        self.assertEqual('${{ needs.prepare-packages.result }}', ci['env']['LEGION_PLAN_RESULT'])
        self.assertEqual('${{ needs.package-part.result }}', ci['env']['LEGION_PART_RESULT'])
        fetch, = [step for step in ci['steps'] if step.get('name') == 'Fetch the completed package tests']
        self.assertEqual('bazel-bep-part-${{ github.run_attempt }}-*', fetch['with']['pattern'])
        self.assertEqual('${{ runner.temp }}/package-results', fetch['with']['path'])

    def test_planning_step_reads_the_merge_parent_not_the_proposed_helpers(self):
        _, verify, _, _, plan = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']['prepare-packages']['steps']
        router = '.github/scripts/ci-package-parts.py'
        self.write(router, SCRIPT.with_name('ci-package-parts.py').read_text())
        self.write('.github/scripts/ci-merge.py', SCRIPT.with_name('ci-merge.py').read_text())
        self.write('.github/changelog-packages', 'packages/envoy\n')
        self.write('packages/dispatch/BUILD.bazel')
        base = self.commit()
        for path in (router, '.github/scripts/ci-required.py'):
            self.write(path, 'raise SystemExit("ran the proposed helper")')
        self.write('packages/dispatch/example')
        proposed = self.commit()
        merge = self.git('commit-tree', 'HEAD^{tree}', '-p', base, '-p', proposed, '-m', 'merge')
        self.git('checkout', '-q', '--detach', merge)
        output = self.root / 'output'
        env = dict(self.env, RUNNER_TEMP=str(self.root), GITHUB_OUTPUT=str(output), GITHUB_SHA=merge,
                   GITHUB_REF='refs/pull/9/merge', PR_HEAD=proposed, PR_NUMBER='9', GITHUB_RUN_ATTEMPT='1')
        for change in ({'PR_HEAD': base}, {'GITHUB_SHA': proposed}, {'PR_NUMBER': '10'}, {}):
            result = subprocess.run(['bash', '-c', verify['run']], cwd=self.root, env=env | change,
                                    capture_output=True, text=True)
            if change:
                self.assertNotEqual(0, result.returncode)
                self.assertFalse(output.exists())
            else:
                self.assertEqual(0, result.returncode, result.stderr)
                self.assertEqual(f'merge={merge}\nbase={base}\nhelper_ref={base}\n', output.read_text())
        self.git('worktree', 'add', '-q', '--detach', 'helpers', base)
        output.unlink()
        result = subprocess.run(['bash', '-c', plan['run']], cwd=self.root, capture_output=True, text=True,
                                env=env | {'GITHUB_WORKSPACE': str(self.root), 'HELPER_REF': base, 'BASE': base,
                                           'MERGE': merge, 'GIT_NO_LAZY_FETCH': '1', 'LEGION_BUILD_SERVICE': 'false'})
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual('parts=["layout","web","other"]\nbuild_service=false\n', output.read_text())

    def test_planner_fetches_the_original_package_list_when_only_that_input_changes(self):
        _, verify, _, _, plan = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']['prepare-packages']['steps']
        self.write('.github/scripts/ci-package-parts.py', SCRIPT.with_name('ci-package-parts.py').read_text())
        self.write('.github/scripts/ci-merge.py', SCRIPT.with_name('ci-merge.py').read_text())
        self.write('.github/changelog-packages', 'packages/envoy\n')
        base = self.commit()
        self.write('.github/changelog-packages', 'packages/dispatch\n')
        proposed = self.commit()
        merge = self.git('commit-tree', 'HEAD^{tree}', '-p', base, '-p', proposed, '-m', 'merge')
        self.git('checkout', '-q', '--detach', merge)
        output = self.root / 'output'
        env = dict(self.env, RUNNER_TEMP=str(self.root), GITHUB_OUTPUT=str(output), GITHUB_SHA=merge, GITHUB_RUN_ATTEMPT='1',
                   GITHUB_REF='refs/pull/9/merge', PR_HEAD=proposed, PR_NUMBER='9', GITHUB_WORKSPACE=str(self.root))
        subprocess.run(['bash', '-c', verify['run']], cwd=self.root, env=env, check=True)
        self.assertEqual(f'merge={merge}\nbase={base}\nhelper_ref={base}\n', output.read_text())
        self.git('worktree', 'add', '-q', '--detach', 'helpers', base)
        subprocess.run(['bash', '-c', plan['run']], cwd=self.root, check=True,
                       env=env | {'HELPER_REF': base, 'BASE': base, 'MERGE': merge, 'GIT_NO_LAZY_FETCH': '1',
                                  'LEGION_BUILD_SERVICE': 'true'})
        trusted, = self.root.glob('prepare-packages.*')
        self.assertEqual('packages/envoy\n', (trusted / 'changelog-packages').read_text())

    def test_larger_tests_run_separately_on_prs(self):
        required = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())
        full = yaml.safe_load((WORKFLOWS / 'ci-full.yaml').read_text())
        self.assertEqual(['pull_request'], list(full[True]))
        self.assertEqual({'types': ['opened', 'ready_for_review', 'labeled']}, full[True]['pull_request'])
        self.assertIn('synchronize', required[True]['pull_request']['types'])
        self.assertEqual(['earlier-run', 'larger'], list(full['jobs']))
        finder = full['jobs']['earlier-run']
        self.assertEqual(['if [[ -n $BUILD_SERVICE ]]; then echo on=true >> "$GITHUB_OUTPUT"; fi',
                          'python3 .github/scripts/full-ci-earlier-run.py'],
                         [step['run'] for step in finder['steps'] if 'run' in step])
        larger = full['jobs']['larger']
        self.assertEqual('Larger package tests', larger['name'])
        self.assertEqual('earlier-run', larger['needs'])
        self.assertEqual('./.github/workflows/ci.yaml', larger['uses'])
        self.assertEqual({'selection': 'larger', 'build-service': "${{ needs.earlier-run.outputs.build-service == 'true' }}"},
                         larger['with'])
        self.assertIn("format('{0}-', inputs.selection)", required['concurrency']['group'])
        job = required['jobs']['ci']
        self.assertEqual("${{ inputs.selection == 'larger' && '-larger' || '' }}", job['env']['LEGION_REPORT_SUFFIX'])
        self.assertEqual('bazel-bep${{ env.LEGION_REPORT_SUFFIX }}', job['steps'][-1]['with']['name'])
        for name in ('Build and test', 'Record failed targets and how Bazel ended'):
            step, = [step for step in job['steps'] if step.get('name') == name]
            self.assertIn('$GITHUB_JOB${LEGION_REPORT_SUFFIX:-}', step['run'])
        self.assertIn("github.event_name == 'pull_request' && inputs.selection != 'affected' && (inputs.selection || 'required')",
                      job['env']['LEGION_PACKAGE_TESTS'])

    def test_larger_tests_divide_among_workers_only_on_the_build_service(self):
        required = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())
        full = yaml.safe_load((WORKFLOWS / 'ci-full.yaml').read_text())
        self.assertEqual({'type': 'boolean', 'default': False}, required[True]['workflow_call']['inputs']['build-service'])
        prepare = required['jobs']['prepare-packages']
        for event, draft, inputs, plans in [
            ('pull_request', False, {}, True),
            ('pull_request', False, {'selection': 'required'}, True),
            ('pull_request', False, {'selection': 'larger', 'build-service': True}, True),
            ('pull_request', False, {'selection': 'larger', 'build-service': False}, False),
            ('pull_request', False, {'selection': 'larger'}, False),
            ('pull_request', False, {'selection': 'affected', 'build-service': True}, False),
            ('pull_request', True, {'selection': 'larger', 'build-service': True}, False),
            ('push', False, {'selection': 'larger', 'build-service': True}, False),
        ]:
            with self.subTest(event=event, draft=draft, inputs=inputs):
                context = {'github': {'event_name': event, 'event': {'pull_request': {'draft': draft}}}, 'inputs': inputs}
                self.assertEqual(plans, github_if(prepare['if'], context))
        finder, larger = full['jobs']['earlier-run'], full['jobs']['larger']
        service, = [step for step in finder['steps'] if step.get('id') == 'service']
        self.assertEqual({'BUILD_SERVICE': '${{ secrets.BUILD_SERVICE }}'}, service['env'])
        self.assertEqual('${{ steps.service.outputs.on }}', finder['outputs']['build-service'])
        output = self.root / 'output'
        for secret, written in [('{"provider": "p"}', 'on=true\n'), ('', '')]:
            with self.subTest(secret=secret):
                output.write_text('')
                subprocess.run(['bash', '-c', service['run']], check=True,
                               env=dict(self.env, BUILD_SERVICE=secret, GITHUB_OUTPUT=str(output)))
                self.assertEqual(written, output.read_text())
                needs = {'needs': {'earlier-run': {'outputs': {'build-service': written.partition('=')[2].strip()}}}}
                self.assertIs(bool(secret), github_value(larger['with']['build-service'], needs))

        # With the build service, the planner divides the base selector's larger tests of the merge.
        plan, = [step for step in prepare['steps'] if step.get('id') == 'plan']
        for router in ('ci-package-parts.py', 'ci-larger-parts.py'):
            self.write(f'.github/scripts/{router}', SCRIPT.with_name(router).read_text())
        self.write('packages/dispatch/BUILD.bazel')
        base = self.commit()
        self.write('.github/scripts/ci-required.py', 'raise SystemExit("ran the proposed selector")')
        self.write('packages/dispatch/example')
        proposed = self.commit()
        merge = self.git('commit-tree', 'HEAD^{tree}', '-p', base, '-p', proposed, '-m', 'merge')
        self.git('checkout', '-q', '--detach', merge)
        per_worker = runpy.run_path(str(SCRIPT.with_name('ci-larger-parts.py')))['LABELS_PER_WORKER']
        labels = [f'//packages/dispatch:e2e_full_shard_{number}' for number in range(1, 9 * per_worker + 20)]
        env = dict(self.env, RUNNER_TEMP=str(self.root), GITHUB_OUTPUT=str(output), GITHUB_SHA=merge, BASE=base, MERGE=merge,
                   GITHUB_WORKSPACE=str(self.root), HELPER_REF='', GIT_NO_LAZY_FETCH='1', SELECTION='larger')

        def run_jobs(outputs, selected, without=''):
            """Run each worker's take and the ci job's check, or its verify without parts, with the env that
            ci.yaml gives each job."""
            needs = {'needs': {'prepare-packages': {'outputs': outputs}}}
            jobs = {}
            for name in ('package-part', 'ci'):
                given = {key: github_value(value, needs) or '' for key, value in required['jobs'][name]['env'].items()
                         if key in ('LEGION_PACKAGE_PARTS', 'LEGION_BUILD_SERVICE', 'LEGION_SELECTION_SHA256') and
                         (name, key) != (without, 'LEGION_BUILD_SERVICE')}
                jobs[name] = {key: value for key, value in self.env.items() if key != 'LEGION_BUILD_SERVICE'} | given | dict(
                    TESTED_SHA=merge, LEGION_BASE_SHA=base, GITHUB_RUN_ID='123', GITHUB_RUN_ATTEMPT='2')
            runner = Path(tempfile.mkdtemp(dir=self.root))
            results = runner / 'package-results'
            results.mkdir()
            ran = []
            for part in json.loads(outputs['parts'] or '[]'):
                worker = runner / part
                worker.mkdir()
                (worker / 'affected-targets.txt').write_text(''.join(label + '\n' for label in selected))
                ran.append(subprocess.run(
                    [sys.executable, '-I', '.github/scripts/ci-larger-parts.py', 'take'], cwd=self.root, text=True,
                    capture_output=True, env=jobs['package-part'] | dict(RUNNER_TEMP=str(worker), LEGION_PACKAGE_PART=part,
                                                                         BEP_DIR=str(results / f'bazel-bep-part-2-{part}'))))
            (runner / 'affected-targets.txt').write_text(''.join(label + '\n' for label in selected))
            ran.append(subprocess.run([sys.executable, '-I', '.github/scripts/ci-larger-parts.py',
                                       'check' if outputs['parts'] else 'verify'], cwd=self.root,
                                      text=True, capture_output=True, env=jobs['ci'] | dict(RUNNER_TEMP=str(runner))))
            return [result.returncode for result in ran], ''.join(result.stderr for result in ran)

        for count, workers, service in [(len(labels), 10, 'true'), (len(labels), 0, 'false'),
                                        (per_worker + 1, 2, 'true'), (per_worker, 0, 'true')]:
            with self.subTest(count=count, service=service):
                env['LEGION_BUILD_SERVICE'] = service
                self.results('source file //:BUILD.bazel\nsource file //packages/dispatch:BUILD.bazel\n' +
                             ''.join(f'sh_test rule {label}\n' for label in labels[:count]))
                output.write_text('')
                result = subprocess.run(['bash', '-c', plan['run']], cwd=self.root, env=env, capture_output=True, text=True)
                self.assertEqual(0, result.returncode, result.stderr)
                parts = json.dumps([str(part) for part in range(1, workers + 1)], separators=(',', ':')) if workers else ''
                selected = sorted(labels[:count])
                planned = hashlib.sha256(''.join(label + '\n' for label in selected).encode()).hexdigest()
                self.assertEqual(f'selection_sha256={planned}\nparts={parts}\nbuild_service={service}\n', output.read_text())
                self.assertIn('^(medium|large|enormous)$', (self.root / 'query').read_text())
                outputs = dict(line.split('=', 1) for line in output.read_text().splitlines())
                if not workers:
                    # The ci job alone runs the tests, after it checks its selection against the plan.
                    self.assertEqual(([0], ''), run_jobs(outputs, selected))
                    codes, errors = run_jobs(outputs, selected[:-1])
                    self.assertEqual([1], codes)
                    self.assertIn('not the planned selection', errors)
                    continue
                # Every worker and the ci job plan again with the switch and selection that prepare-packages
                # passed on; a job without the switch plans no parts and stops.
                self.assertEqual(([0] * (workers + 1), ''), run_jobs(outputs, selected))
                codes, errors = run_jobs(outputs, selected, without='package-part')
                self.assertEqual([1] * workers + [1], codes)
                self.assertIn('do not match', errors)
                codes, errors = run_jobs(outputs, selected, without='ci')
                self.assertEqual([0] * workers + [1], codes)
                self.assertIn('do not match', errors)
                codes, errors = run_jobs(outputs, selected[:-1])
                self.assertEqual([1] * (workers + 1), codes)
                self.assertIn('not the planned selection', errors)
        for outputs, switch in [({}, 'false'), ({'build_service': 'false'}, 'false'), ({'build_service': 'true'}, 'true')]:
            for name in ('package-part', 'ci'):
                needs = {'needs': {'prepare-packages': {'outputs': outputs}}}
                self.assertEqual(switch, github_value(required['jobs'][name]['env']['LEGION_BUILD_SERVICE'], needs))

    def test_one_required_job_of_a_pull_request_checks_the_test_inventory(self):
        self.write('.github/scripts/ci-package-parts.py', SCRIPT.with_name('ci-package-parts.py').read_text())
        jobs = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']
        self.assertNotIn('LEGION_PACKAGE_PART', jobs['ci']['env'])
        self.assertEqual('${{ matrix.part }}', jobs['package-part']['env']['LEGION_PACKAGE_PART'])
        inventory, = [step for step in jobs['ci']['steps'] if step.get('id') == 'inventory']
        self.assertNotIn('if', inventory)
        parts = '["web","other"]'
        for mode, planned, part, checks in [('required', '', None, True), ('required', parts, 'web', True),
                                            ('required', parts, None, False), ('required', parts, 'other', False),
                                            ('larger', '', None, False), ('larger', parts, 'web', False)]:
            env = dict(self.env, GITHUB_WORKSPACE=str(self.root), LEGION_PACKAGE_TESTS=mode, LEGION_PACKAGE_PARTS=planned)
            for name in ('LEGION_BASE_SHA', 'LEGION_PACKAGE_PART'):
                env.pop(name, None)
            if part is not None:
                env['LEGION_PACKAGE_PART'] = part
            result = subprocess.run(['bash', '-c', inventory['run']], cwd=self.root, text=True, capture_output=True,
                                    env=env)
            with self.subTest(mode=mode, parts=planned, part=part):
                if checks:
                    self.assertNotEqual(0, result.returncode)
                    self.assertIn('Missing CI comparison base', result.stderr)
                    self.assertNotIn('checks the test inventory', result.stdout)
                else:
                    self.assertEqual(0, result.returncode, result.stderr)
                    self.assertIn('The first required job checks the test inventory.', result.stdout)

    def test_full_ci_starts_on_a_ready_head_or_the_full_ci_label_alone(self):
        full = yaml.safe_load((WORKFLOWS / 'ci-full.yaml').read_text())
        finder, larger = full['jobs']['earlier-run'], full['jobs']['larger']
        ready, draft = {'draft': False}, {'draft': True}
        for event, starts in [
            ({'action': 'opened', 'pull_request': ready}, True),
            ({'action': 'ready_for_review', 'pull_request': ready}, True),
            ({'action': 'labeled', 'label': {'name': 'full-ci'}, 'pull_request': ready}, True),
            ({'action': 'labeled', 'label': {'name': 'documentation'}, 'pull_request': ready}, False),
            ({'action': 'labeled', 'label': {'name': 'merge-window:held'}, 'pull_request': ready}, False),
            ({'action': 'labeled', 'label': {'name': 'full-ci'}, 'pull_request': draft}, False),
            ({'action': 'opened', 'pull_request': draft}, False),
        ]:
            with self.subTest(event=event):
                self.assertEqual(starts, github_if(finder['if'], {'github': {'event': event}}))
        for result, output, cancelled, starts in [
            ('success', 'false', False, False),
            ('success', 'true', False, True),
            ('success', '', False, True),
            ('success', None, False, True),
            ('failure', None, False, True),
            ('cancelled', None, False, True),
            ('skipped', None, False, False),
            ('success', 'true', True, False),
            ('failure', None, True, False),
        ]:
            with self.subTest(result=result, output=output, cancelled=cancelled):
                outputs = {} if output is None else {'run': output}
                needs = {'needs': {'earlier-run': {'result': result, 'outputs': outputs}}}
                self.assertEqual(starts, github_if(larger['if'], needs, results=[result], cancelled=cancelled))
        spec = importlib.util.spec_from_file_location('full_ci_earlier_run', SCRIPT.with_name('full-ci-earlier-run.py'))
        script = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(script)
        self.assertEqual('ci-full.yaml', script.WORKFLOW)
        self.assertEqual('Find an earlier Full CI run', finder['name'])
        self.assertEqual(finder['name'], script.FINDER)
        self.assertEqual(larger['name'], script.CALLER)
        self.assertEqual(f'./{script.TESTED_WORKFLOW}', larger['uses'])
        name = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']['ci']['name']
        for draft_value, shown in [(False, 'ci'), (True, 'ci (not run)')]:
            with self.subTest(draft=draft_value):
                event = {'github': {'event_name': 'pull_request', 'event': {'pull_request': {'draft': draft_value}}}}
                self.assertEqual(shown, github_value(name, event))
                if not draft_value:
                    self.assertEqual('Larger package tests / ci', f"{larger['name']} / {github_value(name, event)}")
        self.assertEqual('Larger package tests / ci', script.TESTS)
        self.assertIn(f"github.event.label.name == '{script.LABEL}'", finder['if'])

    def test_the_expression_evaluator_follows_github(self):
        for expression, value in [
            ('null == false', True),
            ("'Full-CI' == 'full-ci'", True),
            ("'false' == false", False),
            ("github.missing == ''", True),
            ('!null', True),
            ("'ci' && 'x'", 'x'),
            ("false || 'y'", 'y'),
        ]:
            with self.subTest(expression=expression):
                self.assertEqual(value, github_value(expression, {'github': {}}))
        self.assertFalse(github_if('true', {}, results=['failure']))
        self.assertTrue(github_if('${{ failure() }}', {}, results=['success', 'failure']))
        self.assertTrue(github_if('always()', {}, results=['failure'], cancelled=True))
        self.assertFalse(github_if('!cancelled()', {}, cancelled=True))

    def test_migration_only_change_requires_both_migration_checks(self):
        self.check_migration_selection(change_envoy=False)

    def test_migration_checks_already_selected_by_the_package_run_once(self):
        self.check_migration_selection(change_envoy=True)

    def check_migration_selection(self, *, change_envoy):
        self.write('.github/scripts/ci-package-parts.py', SCRIPT.with_name('ci-package-parts.py').read_text())
        store = 'packages/envoy/internal/cipher/store'
        migration = f'{store}/migrations/0037_pod_carry_launcher.up.sql'
        self.write('packages/envoy/BUILD.bazel')
        self.write(f'{store}/BUILD.bazel')
        self.write(migration, 'SELECT 1;\n')
        self.base = self.commit()
        self.write(migration, '-- edited\nSELECT 1;\n')
        rows = f'source file //{store}:BUILD.bazel\ngo_test rule //{store}:store_test\n'
        if change_envoy:
            self.write('packages/envoy/README.md')
            rows += ('source file //packages/envoy:BUILD.bazel\n'
                     'sh_test rule //packages/envoy:edited_migrations\n'
                     'sh_test rule //packages/envoy:squawk_migrations\n')
        head = self.commit()
        self.comparison(rows)
        self.results(rows)
        steps = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']['ci']['steps']
        select, = [step for step in steps if step.get('id') == 'affected']
        runner = self.root / 'runner'
        runner.mkdir()
        result = subprocess.run(['bash', '-c', select['run']], cwd=self.root, text=True, capture_output=True,
                                env=dict(self.env, LEGION_PACKAGE_TESTS='required', LEGION_PACKAGE_PARTS='',
                                         LEGION_PLAN_RESULT='success', LEGION_PART_RESULT='skipped',
                                         RUNNER_TEMP=str(runner), GITHUB_ENV=str(runner / 'env'),
                                         LEGION_BASE_SHA=self.base, TESTED_SHA=head))
        self.assertEqual(0, result.returncode, result.stderr)
        labels = (runner / 'affected-targets.txt').read_text().splitlines()
        for target in ('//packages/envoy:edited_migrations', '//packages/envoy:squawk_migrations',
                       f'//{store}:store_test'):
            self.assertEqual(1, labels.count(target), (target, labels))

    def test_workflow_uses_only_the_base_selector_and_marks_only_success(self):
        self.write('.github/scripts/ci-package-parts.py', SCRIPT.with_name('ci-package-parts.py').read_text())
        self.write('zeta/BUILD.bazel')
        self.base = self.commit()
        steps = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']['ci']['steps']
        select, = [step for step in steps if step.get('name') == 'Select affected targets with bazel-diff']
        self.write('.github/scripts/ci-required.py', 'print("//:candidate")')
        self.write('zeta/change')
        head = self.commit()
        rows = ('source file //:BUILD.bazel\nsh_test rule //:trusted\n'
                'source file //zeta:BUILD.bazel\nsh_test rule //zeta:trusted\n')
        self.comparison(rows)
        self.results(rows)
        runner = self.root / 'runner'
        runner.mkdir()
        for status, mode, plan, parts in [('7', 'required', 'success', 'skipped'),
                                          ('0', 'required', 'success', 'skipped'),
                                          ('0', 'required', 'skipped', 'skipped'),
                                          ('0', 'required', '', ''),
                                          ('0', 'required', 'success', 'success'),
                                          ('0', 'larger', 'skipped', 'skipped')]:
            environment = runner / 'env'
            environment.write_text('')
            result = subprocess.run(['bash', '-c', select['run']], cwd=self.root, text=True, capture_output=True,
                                    env=dict(self.env, LEGION_PACKAGE_TESTS=mode,
                                             LEGION_PLAN_RESULT=plan, LEGION_PART_RESULT=parts,
                                             RUNNER_TEMP=str(runner), GITHUB_ENV=str(environment),
                                             STATUS=status, LEGION_BASE_SHA=self.base, TESTED_SHA=head))
            if status == '7' or (mode == 'required' and (plan, parts) != ('success', 'skipped')):
                self.assertNotEqual(0, result.returncode)
                self.assertEqual('', environment.read_text())
            else:
                self.assertEqual(0, result.returncode, result.stderr)
                self.assertEqual(f'LEGION_SELECTION_COMPLETE={head}\n', environment.read_text())
                labels = (runner / 'affected-targets.txt').read_text().splitlines()
                self.assertIn('//:trusted', labels)
                self.assertIn('//zeta:trusted', labels)
                self.assertNotIn('//:candidate', labels)
                self.assertEqual(sorted(set(labels)), labels)
                if mode == 'larger':
                    self.assertEqual(['//:trusted', '//zeta:trusted'], labels)
                self.assertIn('^small$' if mode == 'required' else '^(medium|large|enormous)$',
                              (self.root / 'query').read_text())
