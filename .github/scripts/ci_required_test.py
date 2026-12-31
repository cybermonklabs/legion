import ast
import contextlib
import importlib.util
import io
import json
import math
import os
import re
import runpy
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path, PurePosixPath

import yaml

SCRIPT = Path(__file__).absolute().with_name('ci-required.py')
WORKFLOWS = SCRIPT.parents[1] / 'workflows'
REPO = SCRIPT.parents[2]
SELECT_STEP_SCRIPT = '.github/scripts/ci-steps/select-affected-targets.sh'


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
        for name in ('GITHUB_WORKSPACE', 'GITHUB_ACTIONS', 'LEGION_TARGET_BAZEL', 'LEGION_VET_STATUS_FD',
                     'LEGION_CI_BAZELRC', 'LEGION_BUILD_SERVICE', 'BUILD_SERVICE',
                     'ACTIONS_ID_TOKEN_REQUEST_URL', 'ACTIONS_ID_TOKEN_REQUEST_TOKEN'):
            self.env.pop(name, None)
        self.git('init', '-q')
        self.git('config', 'user.email', 'test@example.com')
        self.git('config', 'user.name', 'test')
        self.write('bazel', r'''#!/bin/sh
set -eu
if [ "$1" = --client_debug ]; then
    fixture=$(git rev-parse --git-common-dir)
    config=ci
    for argument; do
        case "$argument" in
            --bazelrc=*) printf '[INFO] Parsing the RcFile %s\n' "${argument#*=}" >&2 ;;
            --build_event_json_file=*) events=${argument#*=} ;;
            --config=remote) config=remote ;;
        esac
    done
    if [ -f "$fixture/ci-rc-paths" ]; then
        while IFS= read -r path; do
            if [ -f "$path" ]; then printf '[INFO] Parsing the RcFile %s/%s\n' "$PWD" "$path" >&2; fi
        done < "$fixture/ci-rc-paths"
    fi
    options='[]'
    if [ -f "$fixture/$config-canonical-options" ]; then options=$(cat "$fixture/$config-canonical-options"); fi
    printf '{"structuredCommandLine":{"commandLineLabel":"canonical","sections":[{"optionList":{"option":%s}}]}}\n' "$options" > "$events"
    printf '{"finished":{"exitCode":{"name":"BUILD_FAILURE","code":1}}}\n' >> "$events"
    printf '  code: TEST_WITH_NOANALYZE\n' >&2
    exit 1
fi
if [ "$1" = build ]; then
    for argument; do
        case "$argument" in
            --target_pattern_file=*) cat "${argument#*=}" > validated-patterns ;;
        esac
    done
    if [ -f broken-requested-package ] ||
       { [ -f broken-load ] && grep -Fxq '//pkg:*' validated-patterns; }; then
        printf '%s\n' 'intentional requested failure' >&2
        exit 1
    fi
    exit 0
fi
status=${STATUS:-0}
if [ -f broken-sibling ]; then
    case "$*" in
        *'//fixtures/...:*'*--keep_going*|*--keep_going*'//fixtures/...:*'*) status=3 ;;
        *'//fixtures/...:*'*) exit 7 ;;
    esac
fi
if [ -f broken-load ]; then
    case "$*" in
        *'"//pkg:*"'*|*'//scripts:child_adoption_test'*'rdeps($graph,'*)
            cat broken-load >&2
            case "$*" in *--keep_going*) status=3 ;; *) exit 7 ;; esac
            ;;
    esac
fi
if [ -f broken-requested-package ]; then
    case "$*" in
        *--client_cwd=*) printf '%s\n' 'intentional requested failure' >&2; exit 7 ;;
    esac
fi
case "$*" in
    *'rdeps($graph,'*) output=proof-query ;;
    *'set(//scripts:*)'*|*'set("//scripts:*")'*) output=${SCRIPT_PACKAGE_QUERY_LOG:-query} ;;
    *) output=query ;;
esac
printf "%s\n" "$@" > "$output"
emit() {
    rows=$(cat "$1")
    if [ -n "$rows" ]; then printf '%s\n' "$rows"; fi
}
case "$*" in
    *'attr(size,'*|*'attr("size",'*)
        case "$*" in
            *'set(//scripts:*)'*|*'set("//scripts:*")'*)
                if [ -f .git/proof-targets ]; then
                    emit .git/proof-targets
                    exit "${STATUS:-0}"
                fi
                ;;
        esac
        case "$*" in
            *--client_cwd=*)
                if [ -f quoted-results ]; then emit quoted-results; else emit results; fi
                ;;
            *)
                emit results
                case "$*" in *'//fixtures/...:*'*) if [ -f quoted-results ]; then emit quoted-results; fi ;; esac
                ;;
        esac
        case "$*" in
            *'//bazel/go:check_go_'*)
                pattern=${*#*'attr(size, "'}
                if [ "$pattern" = "$*" ]; then pattern=${*#*'attr("size", "'}; fi
                pattern=${pattern%%'"'*}
                if [ -n "${WORKSPACE_GUARD_SIZE:-}" ] && printf '%s\n' "$WORKSPACE_GUARD_SIZE" | grep -Eq "$pattern"; then
                    for guard in check_go_mod_tidy check_go_modules_listed check_go_work_sum; do
                        case "$*" in *"//bazel/go:$guard"*) printf '{"type":"RULE","rule":{"name":"//bazel/go:%s","ruleClass":"sh_test"}}\n' "$guard" ;; esac
                    done
                fi
                ;;
        esac
        case "$*" in
            *'//:gazelle_test)'*|*'//:gazelle_test '*|*'"//:gazelle_test"'*)
                if [ -f missing-gazelle ]; then
                    echo "no such target '//:gazelle_test'" >&2
                    exit 1
                fi
                case "$*" in
                    *'attr(size, "^small$"'*|*'attr("size", "^small$"'*)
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
    *'set(//pkg:ci_runner)'*'//pkg:launcher\.sh'*|*'set("//pkg:ci_runner")'*'//pkg:launcher\.sh'*)
        printf '%s\n' '//pkg:ci_runner'
        ;;
    *'set(//pkg:ci_runner)'*|*'set("//pkg:ci_runner")'*)
        ;;
    *'rdeps($graph,'*)
        if [ -f proof-results ]; then cat proof-results
        elif [ -f .git/proof-results ]; then cat .git/proof-results
        fi
        ;;
    *'loadfiles(deps(//scripts:child_adoption_test))'*|*'loadfiles(deps(set("//scripts:child_adoption_test")))'*)
        if [ -f proof-loads ]; then cat proof-loads; fi
        if [ -f .git/proof-loads ]; then cat .git/proof-loads; fi
        ;;
    *'loadfiles(deps(//scripts:'*|*'loadfiles(deps(set("//scripts:'*)
        ;;
    *'loadfiles(deps(//pkg:ci_runner))'*|*'loadfiles(deps(set("//pkg:ci_runner")))'*)
        ;;
    *) exit 2 ;;
esac
exit "$status"
''')
        (self.root / 'bazel').chmod(0o755)
        self.write('.github/scripts/ci-required.py', selector_text('//scripts:known_failure'))
        self.write('.github/scripts/ci-selection-inputs.py', SCRIPT.with_name('ci-selection-inputs.py').read_text())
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

    def commit(self, *paths):
        if paths:
            self.git('add', '--', *paths)
        else:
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

    def test_broker_check_follows_each_runtime_input(self):
        inputs = runpy.run_path(str(SCRIPT))['changed_inputs']
        paths = (
            'scripts/e2e/lib/go-tests-passed.sh',
            'packages/daemon/internal/runtime/sandbox/testdata/golden/pod-with-dispatch-broker.json',
            'packages/envoy/internal/cipher/ciphertest/rig.go',
            'packages/envoy/dispatchbody/body.go',
            'packages/envoy/dispatchwire/github/installation.go',
            'packages/envoy/dispatchwire/report/report.go',
            'packages/envoy/internal/contracts/generated.go',
            'packages/daemon/internal/dispatch/BUILD.bazel',
            'packages/daemon/internal/dispatch/blockref/blockref.go',
            'packages/daemon/internal/daemon/daemon_credentials.go',
        )
        for path in paths:
            self.write(str(Path(path).parent / 'BUILD.bazel'))
            self.write(path)
        base = self.commit()
        with contextlib.chdir(self.root):
            for path in paths:
                with self.subTest(path=path):
                    self.write(path, 'changed')
                    head = self.commit()
                    self.assertIn('dispatch_broker_role_test', inputs(base, head)[-1])
                    base = head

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

    def test_broker_launcher_and_runfiles_declarations_select_their_checks(self):
        selector = runpy.run_path(str(SCRIPT))
        (self.root / 'bazel').unlink()
        self.write('bazel/sh/BUILD.bazel')
        self.write('scripts/e2e/lib/BUILD.bazel')
        self.write('bazel/sh/deadline.sh')
        self.write('bazel/go/BUILD.bazel')
        self.write('bazel/go/services.bzl')
        self.write('bazel/nats/BUILD.bazel')
        self.write('bazel/patches/BUILD.bazel')
        self.write('bazel/postgres/BUILD.bazel')
        self.write('packages/envoy/scripts/BUILD')
        self.write('packages/envoy/scripts/child/BUILD')
        base = self.commit()
        with contextlib.chdir(self.root):
            guard = {'//scripts:broker_role_inputs_test'}
            for path, tests in (
                ('bazel/sh/deadline.sh', {'//scripts:dispatch_broker_role_test'}),
                ('scripts/e2e/lib/BUILD.bazel', guard),
                ('bazel/sh/timed_service.bzl', guard),
                ('bazel/go/services.bzl', guard),
                ('bazel/nats/BUILD.bazel', guard),
                ('bazel/postgres/BUILD.bazel', guard),
                ('BUILD.bazel', guard),
                ('bazel/go/BUILD.bazel', guard),
                ('bazel/patches/service.patch', guard),
                ('packages/envoy/scripts/BUILD', guard),
                ('packages/envoy/scripts/lib/service.bzl', guard),
                ('packages/envoy/scripts/child/BUILD', set()),
                ('packages/envoy/scripts/child/service.bzl', set()),
                ('pkg/BUILD.bazel', set()),
                ('scripts/e2e/lib/unrelated.sh', set()),
            ):
                self.write(path, 'changed')
                head = self.commit()
                with self.subTest(path=path):
                    inputs = selector['changed_inputs'](base, head)
                    self.assertEqual(tests, selector['related_targets'](inputs[1], inputs[6], inputs[-1]))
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

    def test_design_rules_and_the_biome_pin_select_the_real_config_test(self):
        inputs = runpy.run_path(str(SCRIPT))['changed_inputs']
        with contextlib.chdir(self.root):
            for path in ('bun.lock', 'scripts/package.json',
                         'scripts/biome-design/native-control.grit', 'scripts/biome-design/extra/rule.grit',
                         'scripts/check-biome-design.sh'):
                with self.subTest(path=path):
                    self.write(path)
                    head = self.commit()
                    self.assertEqual({'check_biome_design_test'}, inputs(self.base, head)[-1])
                    self.base = head

    def test_design_lint_runs_for_ignore_and_config_changes(self):
        inputs = runpy.run_path(str(SCRIPT))['changed_inputs']
        with contextlib.chdir(self.root):
            for path in ('biome.design.jsonc', '.gitignore', 'packages/dispatch/web/src/.gitignore',
                         'packages/proof-editor/src/ui/biome.jsonc', 'packages/dispatch/web/src/biome.json',
                         'packages/proof-editor/src/ui/.ignore'):
                with self.subTest(path=path):
                    self.write(path)
                    head = self.commit()
                    self.assertEqual({'check_biome_design', 'check_biome_design_test'}, inputs(self.base, head)[-1])
                self.base = head

    def test_design_lint_leaves_symlinks_and_pattern_classes_to_biome(self):
        inputs = runpy.run_path(str(SCRIPT))['changed_inputs']
        self.write('packages/proof-editor/BUILD')
        root = 'packages/proof-editor/src'
        self.write(f'{root}/panel.tsx', 'export const panel = <span />;')
        (self.root / root / '.gitignore').symlink_to('panel.tsx')
        self.write(f'{root}/generated/.gitignore', '/panel[[:digit:]].tsx\n')
        base = self.commit()
        with contextlib.chdir(self.root):
            for path in (f'{root}/panel.tsx', f'{root}/generated/panel1.tsx'):
                with self.subTest(path=path):
                    self.write(path, 'export const panel = <button />;')
                    self.git('add', '-f', '--', path)
                    head = self.commit()
                    self.assertEqual({'check_biome_design'}, inputs(base, head)[-1])
                base = head

    def test_design_lint_runs_even_when_git_ignores_sources(self):
        inputs = runpy.run_path(str(SCRIPT))['changed_inputs']
        self.write('.gitignore', '*.BACKUP.*\ndist/\n')
        for package, sources in [('dispatch', 'web/src'), ('proof-editor', 'src')]:
            root = f'packages/{package}'
            self.write(f'{root}/BUILD')
            self.write(f'{root}/.gitignore', f'/{sources}/parent-ignored.tsx\n!/{sources}/panel.BACKUP.tsx\n')
            self.write(f'{root}/{sources}/.gitignore', '/source-ignored.tsx\n')
            base = self.commit()
            for name in ('parent-ignored.tsx', 'panel.BACKUP.tsx', 'source-ignored.tsx', 'dist/panel.css'):
                with self.subTest(root=root, name=name), contextlib.chdir(self.root):
                    path = f'{root}/{sources}/{name}'
                    self.write(path, 'export const button = <button />;')
                    self.git('add', '-f', '--', path)
                    head = self.commit()
                    self.assertEqual({'check_biome_design'}, inputs(base, head)[-1])
                base = head

    def test_design_plugins_cannot_hide_behind_a_package_boundary(self):
        inputs = runpy.run_path(str(SCRIPT))['changed_inputs']
        for boundary in ('BUILD', 'experimental/BUILD.bazel'):
            with self.subTest(boundary=boundary), contextlib.chdir(self.root):
                self.git('checkout', '-q', '--detach', self.base)
                self.write('scripts/biome-design/experimental/uncovered.grit')
                self.write('scripts/biome-design/' + boundary)
                head = self.commit()
                with self.assertRaisesRegex(SystemExit, 'scripts/biome-design'):
                    inputs(self.base, head)

    def test_design_lint_leaves_deletions_and_exclusions_to_the_wrapper(self):
        inputs = runpy.run_path(str(SCRIPT))['changed_inputs']
        web = 'packages/dispatch/web/src'
        self.write('packages/dispatch/BUILD')
        self.write('packages/proof-editor/BUILD')
        self.write(web + '/panel.tsx')
        self.write(web + '/panel.test.tsx')
        base = self.commit()
        self.write(web + '/panel.test.tsx', 'edited')
        edited = self.commit()
        (self.root / web / 'panel.tsx').unlink()
        deleted = self.commit()
        for path in ('__tests__/widget.ts', '__fixtures__/component.tsx', 'fixtures/site.css', 'tests/other.js',
                     'panel.e2e.ts', 'panel.spec.mjs'):
            self.write('packages/proof-editor/src/' + path)
        excluded = self.commit()
        with contextlib.chdir(self.root):
            for start, end in ((base, edited), (edited, deleted), (deleted, excluded)):
                with self.subTest(start=start):
                    self.git('checkout', '-q', '--detach', end)
                    self.assertEqual({'check_biome_design'}, inputs(start, end)[-1])

    def test_architecture_notes_select_the_front_matter_check(self):
        note = '.dispatch/architecture/dispatch-events.md'
        label = '//packages/envoy/internal/dispatch/architecture/notes:notes_front_matter_test'
        root = 'source file //:BUILD.bazel\n'
        self.write(note)
        self.base = self.commit()
        self.write(note, 'changed')
        edited = self.commit()
        (self.root / note).unlink()
        deleted = self.commit()
        self.write('.dispatch/architecture/new.md')
        renamed = self.commit()
        self.git('checkout', '-q', '--detach', self.base)
        self.write('.dispatch/architecture/nested/other.md')
        self.write('.dispatch/architecture/other.txt')
        self.write('.dispatch/architecture-old/other.md')
        unrelated = self.commit()
        self.write('.dispatch/architecture/new.md')
        added = self.commit()
        workspace = self.comparison(root)
        for head in (edited, deleted, renamed, added):
            with self.subTest(head=head):
                self.git('checkout', '-q', '--detach', head)
                self.assertEqual([label], self.select(head, root).stdout.splitlines())
                for tree in (workspace, self.root):
                    self.assertIn(label, (tree / 'query').read_text())
        self.assertEqual('', self.select(added, root, mode=('larger',)).stdout)
        self.assertNotIn(label, (self.root / 'query').read_text())
        self.git('checkout', '-q', '--detach', unrelated)
        self.assertEqual('', self.select(unrelated, root).stdout)
        for tree in (workspace, self.root):
            self.assertNotIn(label, (tree / 'query').read_text())

    def test_design_sources_select_only_the_design_check_in_required_ci(self):
        design = '//scripts:check_biome_design'
        guides = '//scripts:bun_test_semantic_line_breaks_guides'
        self.results(f'source file //scripts:BUILD\nbun_test rule {design}\nbun_test rule {guides}\n'
                     'bun_test rule //scripts:other', path='script_tests')
        web = 'packages/dispatch/web/src'
        editor = 'packages/proof-editor/src'
        for directory in ('packages/dispatch', 'packages/proof-editor', web + '/child'):
            self.write(directory + '/BUILD')
        self.write(web + '/panel.tsx')
        self.base = self.commit()
        self.write(web + '/panel.tsx', 'changed')
        changed = self.commit()
        self.write(web + '/panel.tsx')
        self.write(editor + '/style.css')
        added = self.commit()
        self.write(web + '/panel.tsx', 'changed')
        self.write('CONTRIBUTING.md')
        both = self.commit()
        self.git('checkout', '-q', '--detach', self.base)
        self.write(web + '/child/unit.ts')
        nested = self.commit()
        self.git('checkout', '-q', '--detach', self.base)
        self.write(web + '/readme.txt')
        self.write(editor + '/panel.tsx.bak')
        non_sources = self.commit()
        self.git('checkout', '-q', '--detach', self.base)
        for path in (web + '-old/panel.tsx', editor + '2/style.css', 'packages/design/theme.ts'):
            self.write(path)
        unrelated = self.commit()
        dispatch = 'source file //packages/dispatch:BUILD\n'
        proof = 'source file //packages/proof-editor:BUILD\n'
        combined = dispatch + proof + 'source file //:BUILD.bazel\n'
        workspace = self.comparison('')
        for head, rows, tests in (
            (changed, dispatch, [design]),
            (added, proof, [design]),
            (both, combined, [guides, design]),
            (nested, f'source file //{web}/child:BUILD\n', [design]),
            (non_sources, dispatch + proof, [design]),
            (unrelated, combined, []),
        ):
            with self.subTest(head=head):
                self.git('checkout', '-q', '--detach', head)
                self.results(rows, path=workspace / 'results')
                self.assertEqual(tests, self.select(head, rows).stdout.splitlines())
        self.git('checkout', '-q', '--detach', both)
        self.assertEqual('', self.select(both, combined, mode=('larger',)).stdout)

    def test_design_lint_selects_every_path_under_either_source_tree(self):
        inputs = runpy.run_path(str(SCRIPT))['changed_inputs']
        roots = {'packages/dispatch': 'web/src', 'packages/proof-editor': 'src'}
        for package in roots:
            self.write(f'{package}/BUILD')
        base = self.commit()
        with contextlib.chdir(self.root):
            for package, source in roots.items():
                for name in ('readme.txt', 'panel.tsx.bak', 'README', 'child/BUILD.bazel'):
                    path = f'{package}/{source}/{name}'
                    with self.subTest(path=path):
                        self.write(path)
                        head = self.commit()
                        self.assertEqual({'check_biome_design'}, inputs(base, head)[-1])
                    base = head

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
        self.assertIn('set("//:*" "//pkg:*" "//pkg/nested:*" "//scripts:*")', query)
        self.assertIn('attr("size", "^small$"', query)
        self.assertIn('--package_path=%workspace%', query)
        self.assertNotIn('//...', query)
        self.assertNotIn(':all', query)

    def test_required_selection_without_known_failures(self):
        self.write('.github/scripts/ci-required.py', selector_text())
        self.base = self.commit()
        self.write('scripts/new')
        head = self.commit()
        rows = 'source file //scripts:BUILD\nsh_test rule //scripts:unit\n'
        self.comparison(rows)
        result = self.select(head, rows)
        self.assertEqual(['//scripts:unit'], result.stdout.splitlines())
        self.assertNotIn('Omitted from required check', result.stderr)

    def test_package_build_file_selects_gazelle(self):
        self.write('pkg/BUILD.bazel', '# changed\n')
        head = self.commit()
        rows = 'source file //pkg:BUILD.bazel\n'
        self.comparison(rows)
        self.assertEqual(['//:gazelle_test'], self.select(head, rows).stdout.splitlines())
        self.assertEqual([], self.select(head, rows, mode=('larger',)).stdout.splitlines())
        self.assertNotIn('//:gazelle_test', (self.root / 'query').read_text())

    def test_missing_gazelle_label_fails_selection(self):
        rule = 'workspace_gazelle_test rule //:gazelle_test'
        self.results(rule, path='gazelle')
        self.base = self.commit()
        self.write('BUILD.bazel', '# renamed the Gazelle target\n')
        self.write('missing-gazelle')
        head = self.commit()
        rows = 'source file //:BUILD.bazel\nsource file //scripts:BUILD\n'
        self.comparison(rows)
        self.results(rows + 'workspace_gazelle_test rule //:gazelle_renamed\n', path='present')
        self.assertIn("no such target '//:gazelle_test'", self.select(head, rows, fails=True).stderr)

    def test_gazelle_made_manual_fails_selection(self):
        rule = 'sh_test rule //:gazelle_test'
        self.write('pkg/BUILD.bazel', '# changed\n')
        self.write('pkg/gazelle.bzl', '# changes the test tags\n')
        self.git('add', '--', 'pkg/BUILD.bazel', 'pkg/gazelle.bzl')
        self.git('commit', '-qm', 'fixture')
        head = self.git('rev-parse', 'HEAD')
        tags = {'//:gazelle_test': ['manual']}
        self.results(rule, tags, path='gazelle')
        rows = 'source file //pkg:BUILD.bazel\nsource file //scripts:BUILD\n'
        self.comparison(rows)
        self.results('source file //:BUILD.bazel\n' + rule, tags, path='present')
        self.assertIn('Required test is no longer small and nonmanual: //:gazelle_test',
                      self.select(head, rows, fails=True).stderr)

    def test_a_gazelle_label_that_names_no_test_fails_selection(self):
        self.write('BUILD.bazel', '# renamed the Gazelle test\n')
        self.write('gazelle_test', 'an exported root file that takes the label\n')
        (self.root / 'gazelle').unlink()
        head = self.commit()
        rows = 'source file //:BUILD.bazel\nsource file //scripts:BUILD\n'
        self.comparison(rows)
        renamed = 'sh_test rule //:gazelle_renamed\n'
        self.results('source file //:BUILD.bazel\n' + renamed, path='present')
        result = self.select(head, rows + renamed, fails=True)
        self.assertIn('Required test is not a small nonmanual test rule: //:gazelle_test', result.stderr)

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

    def test_a_gazelle_test_that_fails_on_main_is_omitted_not_stopped(self):
        path = '.github/scripts/ci-required.py'
        self.write(path, (self.root / path).read_text().replace(
            'KNOWN_FAILURES = {', "KNOWN_FAILURES = {'//:gazelle_test',", 1))
        self.base = self.commit()
        self.write('pkg/BUILD.bazel', '# changed\n')
        head = self.commit()
        rows = 'source file //pkg:BUILD.bazel\n'
        self.comparison(rows)
        result = self.select(head, rows)
        self.assertEqual('', result.stdout)
        self.assertIn('Omitted from required check (fails on main): //:gazelle_test\n', result.stderr)

    def test_a_demotion_exception_does_not_exempt_the_gazelle_test(self):
        path = '.github/scripts/ci-required.py'
        self.write(path, (self.root / path).read_text().replace(
            'DEMOTION_EXCEPTIONS = ', "DEMOTION_EXCEPTIONS = {'//:gazelle_test'} | ", 1))
        self.base = self.commit()
        self.write('pkg/BUILD.bazel', '# changed\n')
        self.write('pkg/gazelle.bzl', '# changes the test tags\n')
        self.git('add', '--', 'pkg/BUILD.bazel', 'pkg/gazelle.bzl')
        self.git('commit', '-qm', 'fixture')
        head = self.git('rev-parse', 'HEAD')
        rule = 'sh_test rule //:gazelle_test'
        tags = {'//:gazelle_test': ['manual']}
        self.results(rule, tags, path='gazelle')
        rows = 'source file //pkg:BUILD.bazel\nsource file //scripts:BUILD\n'
        self.comparison(rows)
        self.results('source file //:BUILD.bazel\n' + rule, tags, path='present')
        result = self.select(head, rows, fails=True)
        self.assertIn('Approved change to required test: //:gazelle_test\n', result.stderr)
        self.assertIn('Required test is not a small nonmanual test rule: //:gazelle_test', result.stderr)

    def test_a_change_gazelle_reads_beyond_build_files_selects_gazelle(self):
        self.write('gazelle', json.dumps({'type': 'RULE', 'rule': {'name': '//:gazelle_test', 'ruleClass': 'workspace_gazelle_test'}}))
        self.write('pkg/lib.go', 'package pkg\n\nimport "fmt"\n')
        self.write('pkg/README.md')
        self.write('pkg/go.sum')
        self.write('pkg/testdata/fixture.go', 'package fixture\n')
        self.write('gen/testdata/wrapped/BUILD.bazel')
        self.write('gen/testdata/wrapped/case_test.go', 'package wrapped\n')
        self.write('patches/gazelle-order-importpaths.patch')
        self.write('patches/rules_go-sdk-package-list.patch')
        base = self.base = self.commit()
        cases = (
            ('pkg/lib.go', 'package pkg\n\nimport "strings"\n', '//pkg:BUILD.bazel', True),
            ('pkg/go.sum', 'changed', '//pkg:BUILD.bazel', True),
            ('pkg/static/page.html', '', '//pkg:BUILD.bazel', True),
            ('pkg/old', None, '//pkg:BUILD.bazel', True),
            ('gen/testdata/wrapped/case_test.go', 'package wrapped\n\nimport "testing"\n',
             '//gen/testdata/wrapped:BUILD.bazel', True),
            ('patches/gazelle-order-importpaths.patch', 'changed', '//:BUILD.bazel', True),
            ('patches/rules_go-sdk-package-list.patch', 'changed', '//:BUILD.bazel', True),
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
                self.assertEqual(selected, '//:gazelle_test' in query)
                self.assertEqual('', larger.stdout)

    def test_a_change_of_source_both_plugins_bundle_selects_their_schema_checks(self):
        related = runpy.run_path(str(SCRIPT))['related_targets']
        checks = {f'//packages/{plugin}:bun_test_schemas_at_import' for plugin in ('pi-envoy', 'pi-legion')}
        packages = {'packages/pi-envoy': '100644', 'packages/pi-legion': '100644'}
        for changed, expected in (('packages/contracts', checks), ('packages/envoy-client', checks),
                                  ('packages/pi-shared', checks), ('packages/contracts/below', checks),
                                  ('packages/contracts-other', set()), ('packages/daemon', set())):
            with self.subTest(changed=changed):
                self.assertEqual(expected, related({changed}, packages, set()))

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
        self.assertEqual(['//:gazelle_test', target, f'//{root}/store:store_test',
                          '//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux'],
                         self.select(head, rows).stdout.splitlines())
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

    def test_grant_changes_select_the_core_and_gcp_render_tests(self):
        grant = 'packages/envoy/natsgrant'
        core = 'packages/envoy/infra/core'
        gcp = 'packages/envoy/infra/gcp'
        dead_code = 'packages/envoy/checks/dead-code'
        order = 'packages/envoy/checks/subject-order'
        for package in (grant, core, gcp, dead_code, order):
            self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write(grant + '/daemon.go')
        head = self.commit()
        builds = ''.join(f'source file //{package}:BUILD.bazel\n' for package in (grant, core, gcp, dead_code, order))
        tests = [f'//{grant}:natsgrant_test', f'//{core}:core_test', f'//{gcp}:gcp_test',
                 *(f'//{gcp}:gcp_test_shard_{part}' for part in (2, 3, 4)),
                 f'//{dead_code}:deadcode_test', f'//{order}:subject_order_test']
        rows = builds + ''.join(f'sh_test rule {label}\n' for label in tests + [
            f'//{core}:core_natslive_test', f'//{gcp}:gcp_test_shards_test', f'//{gcp}:gcp_natslive_test',
            f'//{dead_code}:unused_test'])
        self.comparison(rows)
        result = self.select(head, rows)
        vets = ['//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux']
        self.assertEqual(sorted(['//:gazelle_test', *tests, *vets]),
                         result.stdout.splitlines())
        self.assertNotIn('Changed package: //packages/envoy/infra/', result.stderr)
        self.assertEqual('', self.select(head, f'source file //{grant}:BUILD.bazel\n', mode=('larger',)).stdout)
        target = f'//{gcp}:gcp_test_shard_3'
        self.results(f'source file //{gcp}:BUILD.bazel\nsh_test rule {target}\n', path='present')
        rejected = self.select(head, rows, tags={target: ['manual']}, fails=True)
        self.assertIn('no longer small and nonmanual: ' + target, rejected.stderr)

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
        vets = ['//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux']
        self.assertEqual(sorted(['//:gazelle_test', *tests, added, *vets]), result.stdout.splitlines())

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

    def test_a_change_of_a_pin_or_the_tools_selects_the_worker_pin_test(self):
        related = runpy.run_path(str(SCRIPT))['related_targets']
        for changed, expected in (('', {'//packages/daemon:worker_omp_pin_test'}),
                                  ('bazel/tools', {'//packages/daemon:worker_omp_pin_test'}), ('pkg', set())):
            with self.subTest(changed=changed):
                self.assertEqual(expected, related({changed}, {'packages/daemon': '100644'}, set()))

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

    def test_envoy_changes_select_the_broker_reference_checks(self):
        related = runpy.run_path(str(SCRIPT))['related_targets']
        site = 'docs/site'
        checks = {f'//{site}:broker_reference_test', f'//{site}:broker_refusals_test'}
        for package in ('packages/envoy', 'packages/envoy/internal/cipher/config', 'packages/envoy/cmd/cipherd',
                        'packages/envoy/cmd/cipher-refgen', 'packages/envoy/internal/dispatch/api'):
            with self.subTest(package=package):
                self.assertEqual(checks, related({package}, {site: '100644'}, set()))
                self.assertEqual(set(), related({package}, {}, set()))
        for package in ('packages/envoy-client', 'packages/envoyx/cmd', 'packages', site, ''):
            with self.subTest(package=package):
                self.assertEqual(set(), related({package}, {site: '100644'}, set()))

        config = 'packages/envoy/internal/cipher/config'
        for package in (site, config):
            self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write(config + '/config.go')
        head = self.commit()
        rows = f'source file //{config}:BUILD.bazel\ngo_test rule //{config}:config_test\nsource file //{site}:BUILD.bazel\n'
        rows += ''.join(f'sh_test rule {label}\n' for label in sorted(checks) + [f'//{site}:typecheck'])
        self.comparison(rows)
        result = self.select(head, rows)
        self.assertEqual(sorted(checks | {f'//{config}:config_test', '//packages/envoy:go_vet_darwin',
                                          '//packages/envoy:go_vet_linux', '//:gazelle_test'}),
                         result.stdout.splitlines())
        self.assertNotIn(f'Changed package: //{site}', result.stderr)
        self.assertEqual('', self.select(head, f'source file //{config}:BUILD.bazel\n', mode=('larger',)).stdout)
        for target in sorted(checks):
            with self.subTest(demoted=target):
                self.results(f'source file //{site}:BUILD.bazel\nsh_test rule {target}\n', path='present')
                rejected = self.select(head, rows, tags={target: ['manual']}, fails=True)
                self.assertIn('no longer small and nonmanual: ' + target, rejected.stderr)

    def test_a_deleted_envoy_package_selects_the_broker_checks(self):
        site, gone = 'docs/site', 'packages/envoy/internal/cipher/gone'
        checks = [f'//{site}:broker_reference_test', f'//{site}:broker_refusals_test']
        for path in (site + '/BUILD.bazel', gone + '/BUILD.bazel', gone + '/gone.go'):
            self.write(path)
        self.base = self.commit()
        for path in ('BUILD.bazel', 'gone.go'):
            (self.root / gone / path).unlink()
        head = self.commit()
        tests = ''.join(f'sh_test rule {label}\n' for label in checks)
        builds = f'source file //:BUILD.bazel\nsource file //{site}:BUILD.bazel\n'
        self.comparison(builds + f'source file //{gone}:BUILD.bazel\ngo_test rule //{gone}:gone_test\n' + tests)
        result = self.select(head, builds + tests)
        self.assertEqual(checks, [line for line in result.stdout.splitlines() if line.startswith('//docs/')])
        self.assertIn(f'Removed or renamed required test: //{gone}:gone_test\n', result.stderr)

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
        package = ['//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux', '//packages/envoy:unit']
        gazelle = (False, False, True, False, False, True, False)
        for (self.base, head), selected in zip(zip(commits, commits[1:]), gazelle, strict=True):
            with self.subTest(path=self.git('diff', '--name-only', self.base, head)):
                self.git('checkout', '-q', '--detach', head)
                workspace = self.comparison(build)
                self.assertEqual(['//:gazelle_test'] * selected + package,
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


class GazelleInputsTest(unittest.TestCase):
    def label_path(self, label):
        for prefix in ('@@//', '@//', '//'):
            label = label.removeprefix(prefix)
        package, colon, name = label.partition(':')
        return PurePosixPath(package, name if colon else PurePosixPath(package).name)

    def assert_named(self, paths):
        inputs = runpy.run_path(str(SCRIPT))['GAZELLE_INPUTS']
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull)
        with tempfile.TemporaryDirectory() as work:
            for path in paths:
                self.assertTrue(path.parts and not path.is_absolute() and '..' not in path.parts, path)
                Path(work, path).parent.mkdir(parents=True, exist_ok=True)
                Path(work, path).touch()
            for args in (('init', '-q'), ('add', '-A')):
                subprocess.run(['git', '-C', work, *args], env=env, check=True)
            listed = subprocess.check_output(['git', '-C', work, 'ls-files', '-z', '--', *inputs], env=env, text=True)
        self.assertEqual(set(), {str(path) for path in paths} - set(listed.split('\0')[:-1]))

    def test_gazelle_inputs_name_each_patch_of_gazelle_and_rules_go(self):
        patches = []
        for statement in ast.parse((REPO / 'MODULE.bazel').read_text()).body:
            call = getattr(statement, 'value', None)
            if isinstance(call, ast.Call) and getattr(call.func, 'id', '') == 'single_version_override':
                override = {keyword.arg: ast.literal_eval(keyword.value) for keyword in call.keywords}
                if override['module_name'] in ('gazelle', 'rules_go'):
                    patches += override.get('patches', [])
        self.assertTrue(patches)
        self.assert_named([self.label_path(label) for label in patches])

    def test_gazelle_inputs_name_each_file_type_of_gazelle_files(self):
        calls = [{keyword.arg: keyword.value for keyword in node.keywords}
                 for node in ast.walk(ast.parse((REPO / 'bazel/go/all_files.bzl').read_text())) if isinstance(node, ast.Call)]
        [srcs] = [call['srcs'] for call in calls
                  if 'srcs' in call and 'name' in call and ast.unparse(call['name']) == "'gazelle_files'"]
        [exclude] = [keyword.value for keyword in srcs.keywords if keyword.arg == 'exclude']
        self.assertEqual("['**/testdata/**/*.go'] + exclude", ast.unparse(exclude))
        elsewhere = {'**/*.go', '**/BUILD', '**/BUILD.bazel'}
        include = set(ast.literal_eval(srcs.args[0]))
        self.assertLess(elsewhere, include)
        self.assert_named([PurePosixPath(glob.replace('**/', prefix).replace('*', 'name'))
                           for glob in include - elsewhere for prefix in ('', 'deep/dir/')])


class NativeVetTest(RequiredFixture):
    def setUp(self):
        super().setUp()
        self.write('go.work', 'go 1.30.1\n')
        self.base = self.commit()

    def test_native_vets_run_once_per_module_alongside_aggregate_vets(self):
        modules = {
            'tools': 'go1.30.1',
            'scripts/nats-census': 'go1.30.1',
            'scripts/red-at-base': 'go1.30.1',
            'packages/envoy/alerts/check': 'go1.30.1',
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
        self.assertEqual(['//:gazelle_test', '//:unit',
                          '//packages/daemon:go_vet_darwin', '//packages/daemon:go_vet_e2e',
                          '//packages/envoy/infra:go_vet_darwin', '//packages/envoy/infra:go_vet_live',
                          '//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux'],
                         result.stdout.splitlines())
        expected = [f'{self.root}/{module} off off {version} {action} -mod=readonly ./...'
                    for module, version in sorted(modules.items()) for action in ('list', 'vet')]
        self.assertEqual(expected, log.read_text().splitlines())
        self.env['GO_FAIL'] = 'vet'
        self.assertIn('go vet failed', self.select(head, rows, fails=True).stderr)

    def test_a_changed_workspace_go_vets_each_module_that_uses_it(self):
        for module in ('tools', 'scripts/nats-census', 'packages/envoy/infra/frontdoor-tailscale/servetest'):
            self.write(f'{module}/go.mod')
        self.base = self.commit()
        rows = 'source file //:BUILD.bazel\n'
        self.comparison(rows)
        self.env['WORKSPACE_GUARD_SIZE'] = 'small'
        log = self.stub_go()
        workspace = self.root / 'go.work'

        def tested():
            self.git('add', 'go.work')
            self.git('commit', '-qm', 'fixture')
            log.write_text('')
            return self.git('rev-parse', 'HEAD')

        for text, version in (('go 1.30.2\n', 'go1.30.2'), ('go 1.30.1\n\ntoolchain go1.30.3\n', 'go1.30.3')):
            with self.subTest(text=text):
                workspace.write_text(text)
                self.select(tested(), rows)
                self.assertEqual([f'{self.root}/{module} off off {version} {action} -mod=readonly ./...'
                                  for module in ('scripts/nats-census', 'tools') for action in ('list', 'vet')],
                                 log.read_text().splitlines())
        for text in ('go 1.30\n', 'go 1.30rc1\n', 'go 1.30.2 local\n', 'toolchain golocal\ngo 1.30.2\n', 'use ./tools\n'):
            with self.subTest(text=text):
                workspace.write_text(text)
                self.assertIn('go.work must name the Go', self.select(tested(), rows, fails=True).stderr)
                self.assertEqual('', log.read_text())
        workspace.unlink()
        workspace.symlink_to('tools/go.mod')
        self.assertIn('regular tracked go.work', self.select(tested(), rows, fails=True).stderr)
        workspace.unlink()
        self.assertIn('regular tracked go.work', self.select(tested(), rows, fails=True).stderr)
        self.assertEqual('', log.read_text())

    def test_native_vet_required_even_with_zero_labels(self):
        self.write('scripts/red-at-base/go.mod')
        self.write('scripts/red-at-base/verdict/expected.txt')
        self.base = self.commit()
        self.write('scripts/red-at-base/verdict/expected.txt', 'changed')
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
        self.assertEqual('//:gazelle_test\n', self.select(head, rows).stdout)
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
    def test_workspace_inputs_select_only_the_small_guards_outside_changed_packages(self):
        inputs = ('go.work.sum', 'go.mod', 'go.sum', 'other/nested/go.mod', 'other/go.sum',
                  'packages/daemon/docker/worker.Dockerfile', 'go.work')
        gazelle_reads = {'go.mod', 'go.sum', 'other/nested/go.mod', 'other/go.sum', 'go.work'}
        self.write('go.work')
        self.base = self.commit()
        guards = ['//bazel/go:check_go_modules_listed', '//bazel/go:check_go_work_sum']
        proofs = ['//scripts:child_adoption_test', '//scripts:composed_workflows_test']
        self.results('source file //scripts:BUILD\n' + '\n'.join(f'sh_test rule {label}' for label in proofs),
                     path='.git/proof-targets')
        self.env['SCRIPT_PACKAGE_QUERY_LOG'] = 'script-package-query'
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
                        expected = ['//:gazelle_test'] if path in gazelle_reads and mode == 'required' else []
                        expected += guards if selected else []
                        if path == 'go.work' and mode == 'larger':
                            expected += proofs
                        if path == 'packages/daemon/docker/worker.Dockerfile' and mode == 'required':
                            expected += ['//packages/daemon:go_vet_darwin', '//packages/daemon:go_vet_e2e']
                        self.assertEqual(expected, result.stdout.splitlines())
                        query = (self.root / 'query').read_text()
                        self.assertEqual([related] * len(guards), [f'"{guard}"' in query for guard in guards])
                        self.assertIn(f'attr("size", "{size}"', query)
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
        self.write('go.work', 'go 1.30.1\n')
        for path in ('docs/testdata/one.go', 'scripts/e2e/lib/auth.go',
                     'packages/envoy-client/test/fixtures/ci-report/case.go',
                     'packages/pi-legion/scripts/skill-scenarios/one/main.go'):
            self.write(path)
        self.base = self.commit()
        self.env['WORKSPACE_GUARD_SIZE'] = 'small'

    def fold(self):
        for path in ('go.work', *(f'{module}/go.mod' for module in self.MODULES)):
            (self.root / path).unlink()
        self.write('go.mod', 'module example\n\ngo 1.30.2\n')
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
        self.assertEqual((['//:gazelle_test', '//bazel/go:check_go_mod_tidy', *self.VETS], self.NATIVE),
                         self.selected(self.commit(), self.ROWS + self.SCRIPTS))
        self.assertEqual({'go1.30.2'}, {line.split(' ')[3] for line in (self.root / 'go.log').read_text().splitlines()})

    def test_a_dependency_change_vets_every_tree_of_the_root_module(self):
        self.folded()
        self.write('go.sum', 'raised')
        self.assertEqual((['//:gazelle_test', '//bazel/go:check_go_mod_tidy', *self.VETS], self.NATIVE),
                         self.selected(self.commit(), self.ROWS))

    def test_a_change_vets_only_its_own_tree_of_the_root_module(self):
        self.folded()
        comparison = self.comparison(self.ROWS)
        log = self.stub_go()
        gazelle = '//:gazelle_test'
        for path, labels, calls in (('tools/main.go', [gazelle], ['tools', 'tools']),
                                    ('packages/envoy/main.go', [gazelle, *self.VETS[4:]], []),
                                    ('scripts/nats-census/main.go', [gazelle],
                                     ['scripts/nats-census', 'scripts/nats-census']),
                                    ('scripts/e2e/lib/auth.go', [gazelle], []),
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


class SelectionGuardTest(RequiredFixture):
    def test_larger_checks_proof_inputs_instead_of_selecting_the_whole_scripts_package(self):
        rows = '''source file //scripts:BUILD
sh_test rule //scripts:child_adoption_test
sh_test rule //scripts:composed_workflows_test
sh_test rule //scripts:stage1_skeleton_test
'''
        self.write('scripts/approval-eval/input.json', '{}\n')
        self.write('.git/proof-results')
        result = self.select(self.commit(), rows, mode=('larger',))
        self.assertEqual(['//scripts:stage1_skeleton_test'], result.stdout.splitlines())

        self.write('scripts/e2e/child-adoption.sh', 'exit 1\n')
        self.git('add', 'scripts/e2e/child-adoption.sh')
        self.git('commit', '-qm', 'break a proof input')
        self.write('.git/proof-results', '//scripts:child_adoption_test\n')
        result = self.select(self.git('rev-parse', 'HEAD'), rows, mode=('larger',))
        self.assertEqual(['//scripts:child_adoption_test', '//scripts:stage1_skeleton_test'],
                         result.stdout.splitlines())

    def test_larger_follows_the_root_bazel_version_pin(self):
        composed = '//scripts:composed_workflows_test'
        self.write('.bazelversion', '8.9.0\n')
        self.base = self.commit()
        self.write('.bazelversion', '8.9.1\n')
        self.write('.git/proof-results', composed + '\n')
        self.results('source file //scripts:BUILD\nsh_test rule //scripts:child_adoption_test\n'
                     f'sh_test rule {composed}\n', path='.git/proof-targets')
        result = self.select(self.commit(), 'source file //:BUILD.bazel\n', mode=('larger',))
        self.assertEqual(['//scripts:child_adoption_test', composed], result.stdout.splitlines())

    def test_larger_keeps_eligible_proofs_for_root_configuration(self):
        child = '//scripts:child_adoption_test'
        composed = '//scripts:composed_workflows_test'
        proofs = f'source file //scripts:BUILD\nsh_test rule {child}\nsh_test rule {composed}\n'
        for path in ('.bazelrc', 'WORKSPACE'):
            self.write(path, '# Initial workspace configuration.\n')
        self.base = self.commit('.bazelrc', 'WORKSPACE')
        for path in ('.bazelrc', 'WORKSPACE'):
            with self.subTest(path=path):
                self.git('reset', '--hard', self.base)
                self.write(path, '# Change workspace configuration.\n')
                head = self.commit(path)
                self.results(proofs, path='.git/proof-targets')
                result = self.select(head, 'source file //:BUILD.bazel\n', mode=('larger',))
                self.assertEqual([child, composed], result.stdout.splitlines())
                self.results(proofs, tags={child: ['manual']}, path='.git/proof-targets')
                result = self.select(head, 'source file //:BUILD.bazel\n', mode=('larger',))
                self.assertEqual([composed], result.stdout.splitlines())

    def test_larger_keeps_both_proofs_for_a_transitively_included_module(self):
        self.write('MODULE.bazel', 'include("//pkg:direct.MODULE.bazel")\n')
        self.write('pkg/direct.MODULE.bazel', 'include(\n    "//pkg/nested:leaf.MODULE.bazel",\n)\n')
        path = 'pkg/nested/leaf.MODULE.bazel'
        self.write(path, 'bazel_dep(name = "platforms", version = "1.0.0")\n')
        self.base = self.commit()
        self.write(path, 'bazel_dep(name = "platforms", version = "1.1.0")\n')
        self.assert_larger_keeps_both_proofs(self.commit(path), 'source file //pkg/nested:BUILD')

    def test_larger_keeps_both_proofs_for_root_bazel_files(self):
        for path in ('MODULE.bazel', 'REPO.bazel', 'WORKSPACE.bazel'):
            with self.subTest(path=path):
                self.git('reset', '--hard', self.base)
                self.write(path, '# Global Bazel configuration.\n')
                self.assert_larger_keeps_both_proofs(self.commit(path), 'source file //:BUILD.bazel')

    def test_larger_keeps_both_proofs_for_the_rc_read_by_bazel_setup(self):
        setup = '.github/actions/setup-bazel'
        manifest = f'{setup}/ci-rc-files'
        base = self.base
        for path, build in ((f'{setup}/sandbox.bazelrc', 'source file //:BUILD.bazel'),
                            ('pkg/renamed.bazelrc', 'source file //pkg:BUILD.bazel')):
            with self.subTest(path=path):
                self.git('reset', '--hard', base)
                self.write(manifest, f'{path}\n')
                self.write(path, 'build --spawn_strategy=linux-sandbox\n')
                self.base = self.commit(manifest, path)
                self.write(path, 'build --spawn_strategy=sandboxed\n')
                try:
                    self.assert_larger_keeps_both_proofs(self.commit(path), build)
                finally:
                    self.base = base

    def test_larger_keeps_both_proofs_for_declared_rcs_and_transitive_imports(self):
        manifest = '.github/actions/setup-bazel/ci-rc-files'
        base = self.base
        for name in ('leaf.bazelrc', 'leaf.rc'):
            with self.subTest(name=name):
                self.git('reset', '--hard', base)
                self.write(manifest, 'pkg/outer.bazelrc\n')
                self.write('pkg/outer.bazelrc', 'import %workspace%/pkg/middle.bazelrc\n')
                path = f'pkg/nested/{name}'
                self.write('pkg/middle.bazelrc', f'try-import "%workspace%/{path}"\n')
                self.write(path, 'build --spawn_strategy=linux-sandbox\n')
                self.base = self.commit(manifest, 'pkg/outer.bazelrc', 'pkg/middle.bazelrc', path)
                self.write('.git/ci-rc-paths', f'pkg/outer.bazelrc\npkg/middle.bazelrc\n{path}\n')
                self.write(path, 'build --spawn_strategy=sandboxed\n')
                self.assert_larger_keeps_both_proofs(self.commit(path), 'source file //pkg/nested:BUILD')

    def assert_larger_keeps_both_proofs(self, head, rows):
        proofs = ['//scripts:child_adoption_test', '//scripts:composed_workflows_test']
        self.results('source file //scripts:BUILD\n' + '\n'.join(f'sh_test rule {label}' for label in proofs),
                     path='.git/proof-targets')
        result = self.select(head, rows, mode=('larger',))
        self.assertEqual(proofs, result.stdout.splitlines())

    def test_larger_uses_the_graph_for_unreferenced_non_build_files(self):
        skeleton = '//scripts:stage1_skeleton_test'
        rows = ('source file //scripts:BUILD\nsh_test rule //scripts:child_adoption_test\n'
                f'sh_test rule //scripts:composed_workflows_test\nsh_test rule {skeleton}\n')
        for name in ('notes.bazel', 'local.bazelrc', '.bazelrc', '.bazelversion', 'WORKSPACE'):
            with self.subTest(name=name):
                self.git('reset', '--hard', self.base)
                path = f'scripts/approval-eval/{name}'
                self.write(path, '# An unrelated file.\n')
                result = self.select(self.commit(path), rows, mode=('larger',))
                self.assertEqual([skeleton], result.stdout.splitlines())
                label = re.escape(f'//scripts:approval-eval/{name}')
                self.assertIn(label, (self.root / 'proof-query').read_text())

    def test_larger_follows_declared_bazel_and_starlark_file_data(self):
        child = '//scripts:child_adoption_test'
        self.results(f'source file //scripts:BUILD\nsh_test rule {child}\n', path='.git/proof-targets')
        self.write('.git/proof-results', child + '\n')
        for name in ('proof_data.bazel', 'proof_data.bzl'):
            with self.subTest(name=name):
                self.git('reset', '--hard', self.base)
                path = f'pkg/{name}'
                self.write(path, '# Data read by the proof.\n')
                result = self.select(self.commit(path), 'source file //pkg:BUILD.bazel\n', mode=('larger',))
                self.assertEqual([child], result.stdout.splitlines())
                label = re.escape(f'//pkg:{name}')
                self.assertIn(label, (self.root / 'proof-query').read_text())

    def test_larger_matches_quoted_source_labels_and_skips_unrelated_paths(self):
        child = '//scripts:child_adoption_test'
        composed = '//scripts:composed_workflows_test'
        self.results(f'source file //scripts:BUILD\nsh_test rule {child}\nsh_test rule {composed}\n',
                     path='.git/proof-targets')
        for path, expected in (('pkg/notes with space.txt', []), ('pkg/declared"data', [child]),
                               ('pkg/invalid:label', [])):
            with self.subTest(path=path):
                self.git('reset', '--hard', self.base)
                self.write(path, 'changed')
                self.write('.git/proof-results', '\n'.join(expected))
                result = self.select(self.commit(path), 'source file //pkg:BUILD.bazel\n', mode=('larger',))
                self.assertEqual(expected, result.stdout.splitlines())

    def test_queries_quote_punctuation_in_package_patterns(self):
        names = ('plus+name', 'at@name', 'version...name')
        rows = ''
        for name in names:
            self.write(f'fixtures/{name}/BUILD.bazel')
            rows += f'source file //fixtures/{name}:BUILD.bazel\nsh_test rule //fixtures/{name}:local_test\n'
        self.base = self.commit()
        comparison = self.comparison(rows)
        for name in names:
            self.write(f'fixtures/{name}/fixture.txt')
        head = self.commit(*(f'fixtures/{name}/fixture.txt' for name in names))
        for mode in ('required', 'larger'):
            with self.subTest(mode=mode):
                result = self.select(head, rows, mode=(mode,))
                self.assertEqual(['//fixtures/at@name:local_test', '//fixtures/plus+name:local_test',
                                  '//fixtures/version...name:local_test'], result.stdout.splitlines())
                query = (self.root / 'query').read_text()
                self.assertIn('set("//fixtures/at@name:*" "//fixtures/plus+name:*" "//fixtures/version...name:*")',
                              query)
        base_query = comparison / 'query'
        self.assertTrue(base_query.is_file(), 'Required selection never queried the comparison base')
        self.assertIn('"//fixtures/plus+name:*"', base_query.read_text())

    def test_queries_filter_the_exact_package_with_both_quotes(self):
        package = '''fixtures/odd"'name'''
        self.write(f'{package}/BUILD.bazel')
        self.base = self.commit()
        rows = f'source file //{package}:BUILD.bazel\nsh_test rule //{package}:local_test\n'
        self.comparison(rows)
        path = f'{package}/fixture.txt'
        self.write(path)
        head = self.commit(path)
        result = self.select(head, rows)
        self.assertEqual([f'//{package}:local_test'], result.stdout.splitlines())
        query = (self.root / 'query').read_text()
        self.assertIn(f'--client_cwd={self.root.resolve() / package}\n', query)
        self.assertIn('set(":*")', query)
        self.assertNotIn('/...:*', query)

    def test_queries_a_quoted_package_beside_a_broken_sibling(self):
        package = '''fixtures/odd"'name'''
        self.write(f'{package}/BUILD.bazel')
        self.write('fixtures/unrelated/BUILD.bazel', 'fail("unrelated")\n')
        self.base = self.commit()
        self.write('broken-sibling')
        path = f'{package}/fixture.txt'
        self.write(path)
        head = self.commit(path)
        rows = f'source file //{package}:BUILD.bazel\nsh_test rule //{package}:local_test\n'
        result = self.select(head, rows, mode=('larger',))
        self.assertEqual([f'//{package}:local_test'], result.stdout.splitlines())
        self.assertIn(f'--client_cwd={self.root.resolve() / package}\n', (self.root / 'query').read_text())
        self.write('broken-requested-package')
        result = self.select(head, rows, mode=('larger',), fails=True)
        self.assertIn('intentional requested failure', result.stderr)
        self.assertEqual('', result.stdout)

    def test_larger_selects_both_proofs_for_the_module_lockfile(self):
        self.write('MODULE.bazel.lock', '{"lockFileVersion": 24}\n')
        self.assert_larger_keeps_both_proofs(self.commit('MODULE.bazel.lock'), 'source file //:BUILD.bazel\n')

    def test_larger_selects_both_proofs_for_the_sandbox_hosts_file(self):
        path = '.github/actions/setup-bazel/name-files/hosts'
        self.write(path, '127.0.0.1 localhost\n')
        self.assert_larger_keeps_both_proofs(self.commit(path), 'source file //:BUILD.bazel\n')

    def test_larger_uses_the_ci_launchers_source_closure(self):
        self.write('.bazelrc', 'test --run_under=//pkg:other_runner\n'
                   'test:ci --config=ci-test-env\nbuild:ci-test-env --run_under=//pkg:ci_runner\n')
        self.write('pkg/BUILD.bazel', 'sh_binary(name="ci_runner", srcs=["launcher.sh"])\n'
                   'sh_binary(name="other_runner", srcs=["other.sh"])\n')
        for path in ('pkg/launcher.sh', 'pkg/other.sh'):
            self.write(path, '# original\n')
        self.base = self.commit('.bazelrc', 'pkg/BUILD.bazel', 'pkg/launcher.sh', 'pkg/other.sh')
        self.write('.git/ci-canonical-options', '[{"optionName":"run_under","optionValue":"//pkg:ci_runner"}]')
        self.write('pkg/launcher.sh', '# edited\n')
        self.assert_larger_keeps_both_proofs(self.commit('pkg/launcher.sh'), 'source file //pkg:BUILD.bazel\n')
        self.git('reset', '--hard', self.base)
        self.write('pkg/other.sh', '# edited\n')
        self.assertEqual('', self.select(self.commit('pkg/other.sh'), 'source file //pkg:BUILD.bazel\n',
                                         mode=('larger',)).stdout)

    def test_larger_uses_bazels_normalized_rc_paths(self):
        leaf, unrelated = 'pkg/leaf.rc', 'pkg/unrelated.rc'
        self.write('.bazelrc', f'try-import %workspace%/./{leaf}\n')
        self.write(leaf, '# An optionless import must count.\n')
        self.write(unrelated)
        self.base = self.commit()
        self.write('.git/ci-rc-paths', f'.bazelrc\n./{leaf}\n')
        proofs = ('source file //scripts:BUILD\nsh_test rule //scripts:child_adoption_test\n'
                  'sh_test rule //scripts:composed_workflows_test\n')
        self.results(proofs, path='.git/proof-targets')
        self.write(unrelated, '# Outside the loaded rc set.\n')
        self.assertEqual('', self.select(self.commit(unrelated), 'source file //pkg:BUILD.bazel',
                                         mode=('larger',)).stdout)
        self.git('reset', '--hard', self.base)
        (self.root / leaf).unlink()
        self.assert_larger_keeps_both_proofs(self.commit(leaf), 'source file //pkg:BUILD.bazel')

    def test_larger_follows_each_symlink_in_a_loaded_rc_path(self):
        self.write('.bazelrc', 'import %workspace%/pkg/entry.rc\n')
        self.write('pkg/first.rc', 'build --action_env=FROM_RC=first\n')
        self.write('pkg/second.rc', 'build --action_env=FROM_RC=second\n')
        (self.root / 'pkg/entry.rc').symlink_to('middle.rc')
        middle = self.root / 'pkg/middle.rc'
        middle.symlink_to('first.rc')
        self.base = self.commit()
        self.write('.git/ci-rc-paths', 'pkg/entry.rc\n')
        proofs = ('source file //scripts:BUILD\nsh_test rule //scripts:child_adoption_test\n'
                  'sh_test rule //scripts:composed_workflows_test\n')
        self.results(proofs, path='.git/proof-targets')
        self.write('pkg/second.rc', '# The file is present but Bazel has not loaded it.\n')
        self.assertEqual('', self.select(self.commit('pkg/second.rc'), 'source file //pkg:BUILD.bazel',
                                         mode=('larger',)).stdout)
        self.git('reset', '--hard', self.base)
        middle.unlink()
        middle.symlink_to('second.rc')
        self.assert_larger_keeps_both_proofs(self.commit('pkg/middle.rc'), 'source file //pkg:BUILD.bazel')

    def launcher_fixture(self, *, separate_option):
        launcher, other = '//pkg:ci_runner', '//pkg:other_runner'
        override = f'--run_under={other}'
        self.write('.bazelrc', f'test:ci --run_under={launcher}\n'
                   f'test:ci {override if separate_option else "--define " + override}\n')
        self.write('MODULE.bazel', 'module(name = "fixture")\n')
        self.write('.bazelversion', '8.9.0\n')
        for name in ('launcher.sh', 'other.sh'):
            self.write(f'pkg/{name}', '# original\n')
        self.base = self.commit('.bazelrc', 'MODULE.bazel', '.bazelversion', 'pkg/launcher.sh', 'pkg/other.sh')
        selected = other if separate_option else launcher
        options = [{'optionName': 'run_under', 'optionValue': selected}]
        if not separate_option:
            options.append({'optionName': 'define', 'optionValue': override})
        self.write('.git/ci-canonical-options', json.dumps(options))
        return launcher, other

    def test_larger_uses_bazels_effective_launcher_after_option_value_parsing(self):
        self.launcher_fixture(separate_option=False)
        self.write('pkg/other.sh', '# edited\n')
        rows = 'source file //pkg:BUILD.bazel'
        self.assertEqual('', self.select(self.commit('pkg/other.sh'), rows, mode=('larger',)).stdout)
        self.git('reset', '--hard', self.base)
        self.write('pkg/launcher.sh', '# edited\n')
        self.assert_larger_keeps_both_proofs(self.commit('pkg/launcher.sh'), rows)
        query = (self.root / 'proof-query').read_text()
        self.assertIn('set("//pkg:ci_runner")', query)
        self.assertIn('--config=ci\n', query)

    def test_larger_uses_the_active_remote_test_launcher(self):
        self.launcher_fixture(separate_option=True)
        with (self.root / '.bazelrc').open('a') as rc:
            rc.write('test:remote --run_under=//pkg:ci_runner\n')
        self.base = self.commit('.bazelrc')
        self.write('.git/remote-canonical-options', '[{"optionName":"run_under","optionValue":"//pkg:ci_runner"}]')
        self.write('pkg/launcher.sh', '# edited\n')
        head = self.commit('pkg/launcher.sh')
        rows = 'source file //pkg:BUILD.bazel'
        self.env['LEGION_BUILD_SERVICE'] = 'true'
        self.assertEqual('', self.select(head, rows, mode=('larger',)).stdout)
        self.env['ACTIONS_ID_TOKEN_REQUEST_URL'] = 'https://oidc.example.test'
        self.assert_larger_keeps_both_proofs(head, rows)
        self.assertIn('set("//pkg:ci_runner")', (self.root / 'proof-query').read_text())

    def test_ordinary_uses_bazels_effective_launcher_after_option_value_parsing(self):
        initial = self.base
        for separate in (False, True):
            with self.subTest(separate_option=separate), contextlib.ExitStack() as cleanup:
                self.git('reset', '--hard', initial)
                launcher, other = self.launcher_fixture(separate_option=separate)
                self.write('pkg/launcher.sh', '# edited\n')
                head = self.commit('pkg/launcher.sh')
                trusted = self.comparison('')
                cleanup.callback(self.git, 'worktree', 'remove', '--force', str(trusted))
                step = REPO / SELECT_STEP_SCRIPT
                self.write('bin/bazel-diff', '''#!/bin/bash
set -euo pipefail
case "$1" in
    generate-hashes) echo '{}' > "${@: -1}" ;;
    get-impacted-targets) printf '%s\\n' "$IMPACTED_RUNNER" > "${@: -1}" ;;
    *) exit 2 ;;
esac
''')
                (self.root / 'bin/bazel-diff').chmod(0o755)
                env = dict(self.env, PATH=f'{self.root}/bin:{self.env["PATH"]}',
                           TESTED_SHA=head, LEGION_BASE_SHA=self.base, RUNNER_TEMP=str(self.root),
                           GITHUB_ENV=str(self.root / 'github-env'))
                for name in ('LEGION_PACKAGE_TESTS', 'LEGION_MAIN_COMPARISON',
                             'LEGION_CI_COMPARISON', 'LEGION_SELECT_ALL'):
                    env.pop(name, None)
                for impacted in (launcher, other):
                    result = subprocess.run(['bash', step], cwd=self.root, env=dict(env, IMPACTED_RUNNER=impacted),
                                            capture_output=True, text=True)
                    self.assertEqual(0, result.returncode, result.stderr)
                    self.assertEqual('//...\n' if impacted == (other if separate else launcher) else impacted + '\n',
                                     (self.root / 'affected-targets.txt').read_text())

    def test_larger_uses_the_build_file_bazel_loads(self):
        preferred, ignored = 'scripts/BUILD.bazel', 'scripts/BUILD'
        rows = ('source file //scripts:BUILD.bazel\nsh_test rule //scripts:child_adoption_test\n'
                'sh_test rule //scripts:composed_workflows_test\n')
        definitions = ('sh_test(name="child_adoption_test", srcs=["test.sh"], size="medium")\n'
                       'sh_test(name="composed_workflows_test", srcs=["test.sh"], size="medium")\n')
        self.write(preferred, definitions)
        self.write('scripts/test.sh', '#!/bin/sh\n')
        self.base = self.commit(preferred, 'scripts/test.sh')
        self.write('.git/proof-results')
        self.write(ignored, definitions)
        ignored_rows = rows + 'sh_test rule //scripts:stage1_skeleton_test\n'
        self.assertEqual('', self.select(self.commit(ignored), ignored_rows, mode=('larger',)).stdout)
        query = self.root / 'proof-query'
        self.assertTrue(query.is_file())
        self.assertIn('filter("^(//scripts:BUILD)$", kind("source file", $graph))', query.read_text())
        self.write('.git/proof-results', '//scripts:child_adoption_test\n//scripts:composed_workflows_test\n')
        (self.root / preferred).unlink()
        result = self.select(self.commit(preferred), rows.replace(':BUILD.bazel', ':BUILD'), mode=('larger',))
        self.assertEqual(['//scripts:child_adoption_test', '//scripts:composed_workflows_test'],
                         result.stdout.splitlines())

    def test_larger_queries_a_declared_shadowed_build_as_source(self):
        child = '//scripts:child_adoption_test'
        build = 'scripts/BUILD.bazel'
        self.write(build, 'sh_test(name="child_adoption_test", srcs=["child.sh"], size="medium", data=["BUILD"])\n')
        self.write('scripts/child.sh', '#!/bin/sh\n')
        self.base = self.commit(build, 'scripts/child.sh')
        self.write('scripts/BUILD', 'changed proof data')
        self.write('.git/proof-results', child + '\n')
        rows = (f'source file //scripts:BUILD.bazel\nsh_test rule {child}\n'
                'sh_test rule //scripts:stage1_skeleton_test\n')
        result = self.select(self.commit('scripts/BUILD'), rows, mode=('larger',))
        self.assertEqual([child], result.stdout.splitlines())
        self.assertIn('filter("^(//scripts:BUILD)$", kind("source file", $graph))',
                      (self.root / 'proof-query').read_text())

    def test_larger_follows_rc_imports_after_tokenizing_the_command(self):
        self.write('.bazelrc', 'im"port" %workspace%/pkg/leaf.rc\n')
        self.write('pkg/leaf.rc', 'build --spawn_strategy=sandboxed\n')
        self.base = self.commit('.bazelrc', 'pkg/leaf.rc')
        self.write('.git/ci-rc-paths', '.bazelrc\npkg/leaf.rc\n')
        self.write('pkg/leaf.rc', 'build --spawn_strategy=local\n')
        self.assert_larger_keeps_both_proofs(self.commit('pkg/leaf.rc'), 'source file //pkg:BUILD.bazel\n')

    def test_larger_follows_only_the_rc_imports_matching_the_bazel_pin(self):
        self.write('.bazelversion', '8.9.0\n')
        self.write('.bazelrc', 'try-import-if-bazel-version >99.0.0 %workspace%/pkg/skipped.rc\n'
                   'try-import-if-bazel-version ~8.9 %workspace%/pkg/read.rc\n')
        for path in ('pkg/skipped.rc', 'pkg/read.rc'):
            self.write(path, 'build --spawn_strategy=sandboxed\n')
        self.base = self.commit('.bazelversion', '.bazelrc', 'pkg/skipped.rc', 'pkg/read.rc')
        self.write('.git/ci-rc-paths', '.bazelrc\npkg/read.rc\n')
        self.results('source file //scripts:BUILD\nsh_test rule //scripts:child_adoption_test\n'
                     'sh_test rule //scripts:composed_workflows_test\n', path='.git/proof-targets')
        self.write('pkg/skipped.rc', 'build --spawn_strategy=local\n')
        self.assertEqual('', self.select(self.commit('pkg/skipped.rc'), 'source file //pkg:BUILD.bazel\n',
                                         mode=('larger',)).stdout)
        self.git('reset', '--hard', self.base)
        self.write('pkg/read.rc', 'build --spawn_strategy=local\n')
        self.assert_larger_keeps_both_proofs(self.commit('pkg/read.rc'), 'source file //pkg:BUILD.bazel\n')

    def test_larger_ignores_bazelrc_flags_printed_by_other_commands(self):
        workflow = '.github/workflows/ci-full.yaml'
        self.write(workflow, 'steps:\n  - run: echo --bazelrc=pkg/printed.rc\n')
        self.base = self.commit(workflow)
        proofs = ['//scripts:child_adoption_test', '//scripts:composed_workflows_test']
        self.results('source file //scripts:BUILD\n' + '\n'.join(f'sh_test rule {label}' for label in proofs),
                     path='.git/proof-targets')
        self.write('pkg/printed.rc', 'build --spawn_strategy=local\n')
        self.assertEqual('', self.select(self.commit('pkg/printed.rc'), 'source file //pkg:BUILD.bazel\n',
                                         mode=('larger',)).stdout)

    def test_larger_selects_a_daemon_proof_from_its_go_input(self):
        driver = 'packages/daemon/sub/child_adoption_live_test.go'
        unrelated = 'packages/daemon/sub/unrelated.go'
        build = 'source file //packages/daemon/sub:BUILD.bazel\n'
        self.write(driver, 'package daemon\n')
        self.write(unrelated, 'package daemon\n')
        self.base = self.commit()

        self.write(driver, 'package daemon\n// A change to the proof driver.\n')
        self.write('.git/proof-results', '//scripts:child_adoption_test\n')
        self.results('source file //scripts:BUILD\nsh_test rule //scripts:child_adoption_test\n',
                     path='.git/proof-targets')
        result = self.select(self.commit(), build, mode=('larger',))
        self.assertEqual(['//scripts:child_adoption_test'], result.stdout.splitlines())
        query = (self.root / 'proof-query').read_text()
        self.assertIn('//packages/daemon/sub:child_adoption_live_test\\.go', query)
        self.assertIn('//scripts:child_adoption_test', query)

        self.git('reset', '--hard', self.base)
        self.write(unrelated, 'package daemon\n// A file outside the proof inputs.\n')
        self.write('.git/proof-results')
        self.git('add', '--', unrelated)
        self.git('commit', '-qm', 'change only an unrelated Go file')
        result = self.select(self.git('rev-parse', 'HEAD'), build, mode=('larger',))
        self.assertEqual([], result.stdout.splitlines())
        self.assertIn('//packages/daemon/sub:unrelated\\.go', (self.root / 'proof-query').read_text())

    def test_larger_keeps_manual_daemon_proofs_out_when_their_inputs_change(self):
        self.write('packages/daemon/sub/child_adoption_live_test.go', 'package daemon\n')
        head = self.commit()
        proof = '//scripts:child_adoption_test'
        self.write('.git/proof-results', proof + '\n')
        self.results(f'source file //scripts:BUILD\nsh_test rule {proof}\n',
                     tags={proof: ['manual']}, path='.git/proof-targets')
        result = self.select(head, 'source file //packages/daemon/sub:BUILD.bazel\n', mode=('larger',))
        self.assertEqual([], result.stdout.splitlines())

    def test_larger_selects_daemon_proofs_after_daemon_build_file_changes(self):
        package = 'packages/daemon/internal/daemon'
        driver = 'child_adoption_live_test.go'
        build = f'{package}/BUILD.bazel'
        self.write(build, f'filegroup(name = "daemon_test", srcs = ["{driver}"])\n')
        self.write(f'{package}/{driver}', 'package daemon\n')
        self.base = self.commit()
        self.write(build, 'filegroup(name = "daemon_test", srcs = [])\n')
        proofs = ['//scripts:child_adoption_test', '//scripts:composed_workflows_test']
        self.write('.git/proof-results', '\n'.join(proofs) + '\n')
        self.results('source file //scripts:BUILD\n' + '\n'.join(f'sh_test rule {proof}' for proof in proofs),
                     path='.git/proof-targets')
        rows = f'source file //{package}:BUILD.bazel\nsh_test rule //{package}:local_test\n'
        result = self.select(self.commit(), rows, mode=('larger',))
        self.assertEqual([f'//{package}:local_test', *proofs], result.stdout.splitlines())
        self.assertIn(f'filter("^(//{package}:)"', (self.root / 'proof-query').read_text())

    def test_larger_selects_a_proof_that_loses_a_deleted_build_package(self):
        macro = 'scripts/e2e/lib/proofs.bzl'
        proof = '//scripts:child_adoption_test'
        self.write('scripts/e2e/lib/BUILD.bazel')
        self.write(macro, 'child_data = ["//pkg/nested:fixture"]\n')
        self.write('pkg/nested/BUILD', 'filegroup(name = "fixture", srcs = ["removed"])\n')
        self.base = self.commit()
        comparison = self.comparison('')
        self.write('base/proof-results', proof + '\n')
        (self.root / 'pkg/nested/BUILD').unlink()
        self.write(macro, 'child_data = []\n')
        self.git('commit', '-qam', 'remove the old proof input and its package')
        rows = 'source file //pkg:BUILD.bazel\nsource file //scripts/e2e/lib:BUILD.bazel\n'
        proof_rows = f'source file //scripts:BUILD\nsh_test rule {proof}\n'
        self.results(proof_rows, path='.git/proof-targets')
        result = self.select(self.git('rev-parse', 'HEAD'), rows, mode=('larger',))
        self.assertEqual([proof], result.stdout.splitlines())
        self.assertIn('//pkg/nested:', (comparison / 'proof-query').read_text())

        self.write(macro, 'child_data = []\nchild_tags = ["manual"]\n')
        self.git('commit', '-qam', 'mark the proof manual')
        self.results(proof_rows, tags={proof: ['manual']}, path='.git/proof-targets')
        result = self.select(self.git('rev-parse', 'HEAD'), rows, mode=('larger',))
        self.assertEqual([], result.stdout.splitlines())

    def test_larger_selects_a_proof_that_loads_changed_starlark_in_another_package(self):
        macro = 'pkg/defs.bzl'
        proof = '//scripts:child_adoption_test'
        self.write(macro, 'driver_data = []\n')
        self.base = self.commit()
        self.comparison('')
        self.write(macro, 'driver_data = ["input"]\n')
        self.write('.git/proof-loads', '//pkg:defs.bzl\n')
        self.results(f'source file //scripts:BUILD\nsh_test rule {proof}\n', path='.git/proof-targets')
        self.git('add', macro)
        self.git('commit', '-qm', 'change the loaded macro')
        result = self.select(self.git('rev-parse', 'HEAD'), 'source file //pkg:BUILD.bazel\n', mode=('larger',))
        self.assertEqual([proof], result.stdout.splitlines())

    def test_larger_selects_a_proof_that_loses_a_globbed_input(self):
        fixture = 'pkg/nested/removed'
        proof = '//scripts:child_adoption_test'
        comparison = self.comparison('')
        self.write('base/proof-results', proof + '\n')
        (self.root / fixture).unlink()
        self.git('commit', '-qam', 'remove a globbed input without changing the package')
        self.results(f'source file //scripts:BUILD\nsh_test rule {proof}\n', path='.git/proof-targets')
        result = self.select(self.git('rev-parse', 'HEAD'), 'source file //pkg/nested:BUILD\n', mode=('larger',))
        self.assertEqual([proof], result.stdout.splitlines())
        self.assertIn('//pkg/nested:removed', (comparison / 'proof-query').read_text())

    def test_larger_ignores_new_subpackage_with_no_proof_inputs(self):
        child = '//scripts:child_adoption_test'
        self.write('scripts/unrelated/notes.txt')
        self.base = self.commit('scripts/unrelated/notes.txt')
        comparison = self.comparison('')
        build = 'scripts/unrelated/BUILD.bazel'
        self.write(build)
        rows = (f'source file //scripts:BUILD\nsh_test rule {child}\n'
                'source file //scripts/unrelated:BUILD.bazel\n')
        result = self.select(self.commit(build), rows, mode=('larger',))
        self.assertEqual([], result.stdout.splitlines())
        for tree in (self.root, comparison):
            query = (tree / 'proof-query').read_text()
            self.assertNotIn('filter("^(//scripts:)', query)

    def test_larger_ignores_removed_subpackage_with_no_proof_inputs(self):
        build = 'scripts/unrelated/BUILD.bazel'
        self.write(build)
        self.write('scripts/unrelated/notes.txt')
        self.base = self.commit(build, 'scripts/unrelated/notes.txt')
        self.comparison('')
        (self.root / build).unlink()
        rows = ('source file //scripts:BUILD\nsh_test rule //scripts:child_adoption_test\n'
                'sh_test rule //scripts:composed_workflows_test\n')
        result = self.select(self.commit(build), rows, mode=('larger',))
        self.assertEqual('', result.stdout)
        query = (self.root / 'proof-query').read_text()
        self.assertIn('filter("^(//scripts:unrelated/)", kind("source file", $graph))', query)
        self.assertNotIn('filter("^(//scripts:)', query)

    def test_larger_selects_old_owner_inputs_moved_into_a_new_subpackage(self):
        child, composed = '//scripts:child_adoption_test', '//scripts:composed_workflows_test'
        self.write('scripts/BUILD', 'filegroup(name="inputs", srcs=glob(["owned/*.txt"]))\n')
        self.write('scripts/owned/input.txt', 'old proof data')
        self.base = self.commit('scripts/BUILD', 'scripts/owned/input.txt')
        comparison = self.comparison('')
        self.write('base/proof-results', child + '\n')
        build = 'scripts/owned/BUILD.bazel'
        self.write(build)
        rows = (f'source file //scripts:BUILD\nsh_test rule {child}\nsh_test rule {composed}\n'
                'source file //scripts/owned:BUILD.bazel\n')
        result = self.select(self.commit(build), rows, mode=('larger',))
        self.assertEqual([child], result.stdout.splitlines())
        query = (comparison / 'proof-query').read_text()
        self.assertIn('filter("^(//scripts:owned/)", kind("source file", $graph))', query)
        self.assertNotIn('filter("^(//scripts:)', query)

    def test_larger_uses_base_loads_even_if_the_new_boundary_breaks_them(self):
        child = '//scripts:child_adoption_test'
        package = '''fixtures/odd"'name'''
        self.write('pkg/moved/defs.bzl', 'data = []\n')
        self.write('pkg/BUILD.bazel', 'load(":moved/defs.bzl", "data")\n')
        self.write(f'{package}/BUILD.bazel')
        self.base = self.commit('pkg/moved/defs.bzl', 'pkg/BUILD.bazel', f'{package}/BUILD.bazel')
        comparison = self.comparison('')
        build = 'pkg/moved/BUILD.bazel'
        self.write(build)
        head = self.commit(build)
        rows = 'source file //pkg/moved:BUILD.bazel\n'
        self.assertEqual('', self.select(head, rows + 'source file //pkg:BUILD.bazel\n',
                                         mode=('larger',)).stdout)
        self.write(comparison / 'proof-loads', '//pkg:moved/defs.bzl\n')
        self.write('broken-load', "ERROR: error loading package 'pkg': "
                   "Label '//pkg:moved/defs.bzl' is invalid because 'pkg/moved' is a subpackage\n")
        self.results(f'source file //scripts:BUILD\nsh_test rule {child}\n'
                     'sh_test rule //scripts:composed_workflows_test\n', path='.git/proof-targets')
        result = self.select(head, rows, mode=('larger',))
        self.assertEqual([child], result.stdout.splitlines())

        path = f'{package}/fixture.txt'
        self.write(path)
        self.write('broken-sibling')
        local_test = f'//{package}:local_test'
        self.results(f'source file //{package}:BUILD.bazel\nsh_test rule {local_test}\n', path='quoted-results')
        result = self.select(self.commit(path), rows, mode=('larger',))
        self.assertEqual([local_test, child], result.stdout.splitlines())

    def test_larger_selects_head_dependencies_in_a_new_subpackage(self):
        composed = '//scripts:composed_workflows_test'
        self.comparison('')
        build = 'scripts/new/BUILD.bazel'
        self.write(build, 'filegroup(name="inputs")\n')
        self.write('.git/proof-results', composed + '\n')
        rows = (f'source file //scripts:BUILD\nsh_test rule {composed}\n'
                'source file //scripts/new:BUILD.bazel\n')
        result = self.select(self.commit(build), rows, mode=('larger',))
        self.assertEqual([composed], result.stdout.splitlines())
        query = (self.root / 'proof-query').read_text()
        self.assertIn('filter("^(//scripts/new:)", $graph)', query)
        self.assertNotIn('filter("^(//scripts:)', query)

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
        self.assertIn('attr("size", "^(medium|large|enormous)$"', (self.root / 'query').read_text())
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
        self.assertEqual(['//:gazelle_test', '//pkg/promoted:child', '//pkg:parent'], result.stdout.splitlines())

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
        self.assertIn('attr("size", "^small$"', (workspace / 'query').read_text())
        self.assertNotIn('attr("size",', (self.root / 'query').read_text())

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
        self.assertEqual(['//:gazelle_test', '//pkg/new:moved', '//pkg:new_name'], result.stdout.splitlines())
        for label in ('//pkg:deleted', '//pkg:old_name', '//pkg/nested:moved'):
            self.assertIn(f'Removed or renamed required test: {label}\n', result.stderr)
        self.assertIn('set("//pkg:*" "//pkg/nested:*" "//:gazelle_test")', (workspace / 'query').read_text())
        self.assertIn('set("//pkg:*")', (self.root / 'query').read_text())

    def test_known_failure_and_previously_manual_tests_are_not_protected(self):
        self.write('scripts/BUILD', 'changed')
        head = self.commit()
        build = 'source file //scripts:BUILD\n'
        rows = build + 'sh_test rule //scripts:known_failure\nsh_test rule //scripts:manual\n'
        tags = {'//scripts:manual': ['manual']}
        self.comparison(rows, tags)
        result = self.select(head, rows, tags=tags)
        self.assertEqual('//:gazelle_test\n', result.stdout)
        self.assertIn('fails on main): //scripts:known_failure\n', result.stderr)
        self.assertEqual('//:gazelle_test\n', self.select(head, build).stdout)

    def test_only_the_base_can_grant_an_exact_label_exception(self):
        path = '.github/scripts/ci-required.py'
        script = selector_text()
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

    def test_a_change_cannot_drop_a_broker_check_that_the_selector_names(self):
        site, config = 'docs/site', 'packages/envoy/internal/cipher/config'
        checks = [f'//{site}:broker_reference_test', f'//{site}:broker_refusals_test']
        for package in (site, config):
            self.write(package + '/BUILD.bazel')
        self.base = self.commit()
        self.write(site + '/BUILD.bazel', 'renamed')
        renamed = self.commit()
        site_build = f'source file //{site}:BUILD.bazel\n'
        tests = ''.join(f'sh_test rule {label}\n' for label in checks)
        workspace = self.comparison(site_build + tests)
        survivors = site_build + f'sh_test rule //{site}:renamed_test\nsh_test rule {checks[1]}\n'
        self.results(survivors, path='present')
        rejected = self.select(renamed, survivors, fails=True)
        self.assertIn(f'Removed or renamed a required test that the selector names: {checks[0]}\n', rejected.stderr)
        self.assertNotIn(f'Removed or renamed required test: {checks[0]}', rejected.stderr)
        self.assertIn('RELATED_TESTS', rejected.stderr)
        self.git('worktree', 'remove', '--force', str(workspace))

        self.write(config + '/config.go')
        (self.root / site / 'BUILD.bazel').unlink()
        deleted = self.commit()
        builds = f'source file //:BUILD.bazel\nsource file //{config}:BUILD.bazel\n'
        self.comparison(builds + site_build + tests)
        rejected = self.select(deleted, builds, fails=True)
        for label in checks:
            self.assertIn(f'Removed or renamed a required test that the selector names: {label}\n', rejected.stderr)

    def test_an_exception_on_the_base_lets_a_change_drop_a_broker_check(self):
        site = 'docs/site'
        check = f'//{site}:broker_reference_test'
        exception = f"DEMOTION_EXCEPTIONS = {{'{check}'}} | "
        self.write('.github/scripts/ci-required.py', selector_text().replace('DEMOTION_EXCEPTIONS = ', exception))
        self.write(site + '/BUILD.bazel')
        self.base = self.commit()
        self.write(site + '/BUILD.bazel', 'renamed')
        head = self.commit()
        site_build = f'source file //{site}:BUILD.bazel\n'
        self.comparison(site_build + f'sh_test rule {check}\n')
        survivors = site_build + f'sh_test rule //{site}:renamed_test\n'
        self.results(survivors, path='present')
        result = self.select(head, survivors)
        self.assertEqual(f'//:gazelle_test\n//{site}:renamed_test\n', result.stdout)
        self.assertIn(f'Approved change to required test: {check}\n', result.stderr)
        self.assertNotIn('selector names', result.stderr)

    def test_a_change_cannot_drop_a_model_render_pin_or_script_test_that_the_selector_names(self):
        fence = 'packages/envoy/internal/dispatch/legion/fencemodel'
        for build, name in ((fence + '/BUILD.bazel', 'formal_model_dispatch_fence'),
                            ('packages/envoy/infra/gcp/BUILD.bazel', 'gcp_test_shard_3'),
                            ('packages/daemon/BUILD.bazel', 'worker_omp_pin_test'),
                            ('scripts/BUILD', 'check_biome_design')):
            package, _, file = build.rpartition('/')
            label = f'//{package}:{name}'
            with self.subTest(label=label):
                self.write(build, 'before')
                self.base = self.commit()
                self.write(build, 'renamed')
                head = self.commit()
                rows = f'source file //{package}:{file}\n'
                workspace = self.comparison(rows + f'sh_test rule {label}\n')
                try:
                    survivors = rows + f'sh_test rule //{package}:renamed_test\n'
                    self.results(survivors, path='present')
                    rejected = self.select(head, survivors, fails=True)
                    self.assertIn(f'Removed or renamed a required test that the selector names: {label}\n',
                                  rejected.stderr)
                finally:
                    self.git('worktree', 'remove', '--force', str(workspace))

    def test_known_failures_cannot_hide_a_dropped_test_that_the_selector_names(self):
        site = 'docs/site'
        checks = [f'//{site}:broker_reference_test', f'//{site}:broker_refusals_test']
        self.write('.github/scripts/ci-required.py', selector_text(checks[0]))
        self.write(site + '/BUILD.bazel')
        self.base = self.commit()
        self.write(site + '/BUILD.bazel', 'renamed')
        head = self.commit()
        site_build = f'source file //{site}:BUILD.bazel\n'
        rows = site_build + ''.join(f'sh_test rule {label}\n' for label in checks)
        self.comparison(rows)
        kept = self.select(head, rows)
        self.assertEqual(f'//:gazelle_test\n{checks[1]}\n', kept.stdout)
        self.assertIn(f'Omitted from required check (fails on main): {checks[0]}\n', kept.stderr)
        survivors = site_build + f'sh_test rule //{site}:renamed_test\nsh_test rule {checks[1]}\n'
        self.results(survivors, path='present')
        rejected = self.select(head, survivors, fails=True)
        self.assertIn(f'Removed or renamed a required test that the selector names: {checks[0]}\n', rejected.stderr)

    def test_known_failures_cannot_hide_a_deleted_migration_check(self):
        squawk = '//packages/envoy:squawk_migrations'
        self.write('.github/scripts/ci-required.py', selector_text(squawk, always_required=True))
        self.assert_a_listed_check_cannot_go('packages/envoy', squawk, '//packages/envoy:edited_migrations')

    def test_known_failures_cannot_hide_a_deleted_docs_site_build(self):
        self.env.update(LEGION_BUILD_SERVICE='true', ACTIONS_ID_TOKEN_REQUEST_URL='https://token.invalid')
        self.write('.github/scripts/ci-required.py', selector_text('//docs/site:build'))
        self.assert_a_listed_check_cannot_go('docs/site', '//docs/site:build', '//docs/site:typecheck')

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
        self.results(survivors, path='present')
        rejected = self.select(head, survivors, fails=True)
        self.assertIn(f'Removed or renamed a check that every pull request runs: {check}\n', rejected.stderr)

    def test_a_macro_change_compares_each_test_that_the_selector_names(self):
        gcp = 'packages/envoy/infra/gcp'
        shard = f'//{gcp}:gcp_test_shard_3'
        self.write(gcp + '/BUILD.bazel')
        self.write('pkg/macros.bzl', 'before')
        self.base = self.commit()
        self.write('pkg/macros.bzl', 'renamed')
        head = self.commit()
        builds = f'source file //pkg:BUILD.bazel\nsource file //scripts:BUILD\nsource file //{gcp}:BUILD.bazel\n'
        workspace = self.comparison(builds + f'sh_test rule {shard}\n')
        self.assertEqual('//:gazelle_test\n', self.select(head, builds + f'sh_test rule {shard}\n').stdout)
        for query in (workspace / 'query', self.root / 'query'):
            self.assertIn(f'//{gcp}:*', query.read_text())
        self.results(f'source file //{gcp}:BUILD.bazel\n', path='present')
        rejected = self.select(head, builds, fails=True)
        self.assertIn(f'Removed or renamed a required test that the selector names: {shard}\n', rejected.stderr)
        self.git('worktree', 'remove', '--force', str(workspace))

        self.base = head
        self.write('pkg/new')
        self.git('add', '--', 'pkg/new')
        self.git('commit', '-qm', 'fixture')
        plain = self.git('rev-parse', 'HEAD')
        build = 'source file //pkg:BUILD.bazel\n'
        workspace = self.comparison(build)
        self.select(plain, build)
        for query in (workspace / 'query', self.root / 'query'):
            self.assertNotIn(gcp, query.read_text())

    def test_the_selector_refuses_to_drop_each_test_that_it_names(self):
        added = {node.args[0].value for node in ast.walk(ast.parse(SCRIPT.read_text()))
                 if isinstance(node, ast.Call) and ast.unparse(node.func) == 'script_tests.add'}
        self.assertTrue(added)
        selector = runpy.run_path(str(SCRIPT))
        check = selector['check_demotions']
        check.__globals__.update(query_labels=lambda *args, **kwargs: set(), DEMOTION_EXCEPTIONS=set())
        for label in sorted({f'//scripts:{name}' for name in added} | selector['NAMED_LABELS']):
            with self.subTest(label=label), contextlib.redirect_stderr(io.StringIO()) as stderr:
                with self.assertRaises(SystemExit):
                    check({label}, set())
                self.assertIn(f'that the selector names: {label}\n', stderr.getvalue())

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
        proof = '//scripts:child_adoption_test'
        self.results(f'source file //scripts:BUILD\nsh_test rule {proof}\n', path='.git/proof-targets')
        result = self.select(head, build, mode=('larger',))
        self.assertEqual(f'{proof}\n', result.stdout)
        self.assertIn('Cannot follow shared Bazel inputs:', result.stderr)

        self.env['LEGION_TARGET_BAZEL'] = str(workspace / 'bazel')
        result = self.select(head, build, mode=('larger',))
        self.assertEqual('', result.stdout)
        self.assertNotIn('Cannot follow shared Bazel inputs:', result.stderr)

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
        workspace = self.comparison('')
        for path in ('pkg/bad:package/BUILD', 'pkg/.../BUILD'):
            with self.subTest(path=path):
                self.write(path)
                result = self.select(self.commit(path), fails=True)
                self.assertIn('Cannot query package', result.stderr)
                self.assertFalse((self.root / 'query').exists())
                self.assertFalse((workspace / 'query').exists())
                self.git('reset', '--hard', self.base)
        (self.root / 'pkg/BUILD.bazel').unlink()
        (self.root / 'pkg/BUILD.bazel').symlink_to('../BUILD.bazel')
        result = self.select(self.commit('pkg/BUILD.bazel'), fails=True)
        self.assertIn('No regular BUILD file owns', result.stderr)
        self.assertFalse((self.root / 'query').exists())

    def test_package_parts_are_only_for_ready_prs_and_ci_judges_cancelled_helpers(self):
        jobs = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']
        self.assertEqual({'ci', 'prepare-packages', 'package-part'}, set(jobs))
        prepare, worker, ci = (jobs[name] for name in ('prepare-packages', 'package-part', 'ci'))
        self.assertEqual("github.event_name == 'pull_request' && !github.event.pull_request.draft && "
                         "(!inputs.selection || inputs.selection == 'required')",
                         prepare['if'])
        tested, merge, helpers, plan = prepare['steps']
        self.assertEqual('source', tested['with']['path'])
        self.assertEqual(2, tested['with']['fetch-depth'])
        self.assertEqual('merge', merge['id'])
        self.assertEqual('python3 -I .github/scripts/ci-merge.py choose', merge['run'])
        self.assertEqual('source', merge['working-directory'])
        self.assertEqual("steps.merge.outputs.helper_ref != ''", helpers['if'])
        self.assertEqual('${{ steps.merge.outputs.helper_ref }}', helpers['with']['ref'])
        self.assertEqual('helpers', helpers['with']['path'])
        for checkout in (tested, helpers):
            self.assertEqual('.github/scripts', checkout['with']['sparse-checkout'])
            self.assertIs(checkout['with']['persist-credentials'], False)
        self.assertEqual('source', plan['working-directory'])
        self.assertEqual(helpers['with']['ref'], plan['env']['HELPER_REF'])
        self.assertEqual('1', plan['env']['GIT_NO_LAZY_FETCH'])
        self.assertIn('cat-file blob "$BASE:.github/$helper"', plan['run'])
        self.assertIn('python3 -I "$trusted/scripts/ci-package-parts.py" plan "$BASE" "$MERGE"', plan['run'])
        chosen = {name: f'${{{{ steps.merge.outputs.{name} }}}}' for name in ('merge', 'base')}
        self.assertEqual({'BASE': chosen['base'], 'MERGE': chosen['merge']},
                         {name: plan['env'][name] for name in ('BASE', 'MERGE')})
        self.assertEqual({'parts': '${{ steps.plan.outputs.parts }}', 'attempt': '${{ steps.plan.outputs.attempt }}'}
                         | chosen, prepare['outputs'])
        self.assertEqual('${{ needs.prepare-packages.outputs.attempt }}', worker['env']['LEGION_PLAN_ATTEMPT'])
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
        self.assertEqual('required', worker['env']['LEGION_PACKAGE_TESTS'])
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
        _, verify, _, plan = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']['prepare-packages']['steps']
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
                                           'MERGE': merge, 'GIT_NO_LAZY_FETCH': '1', 'GITHUB_RUN_ATTEMPT': '2'})
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual('parts=["layout","web","other"]\nattempt=2\n', output.read_text())

    def test_planner_fetches_the_original_package_list_when_only_that_input_changes(self):
        _, verify, _, plan = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']['prepare-packages']['steps']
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
                       env=env | {'HELPER_REF': base, 'BASE': base, 'MERGE': merge, 'GIT_NO_LAZY_FETCH': '1'})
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
        self.assertEqual(['python3 .github/scripts/full-ci-earlier-run.py'],
                         [step['run'] for step in finder['steps'] if 'run' in step])
        larger = full['jobs']['larger']
        self.assertEqual('Larger package tests', larger['name'])
        self.assertEqual('earlier-run', larger['needs'])
        self.assertEqual('./.github/workflows/ci.yaml', larger['uses'])
        self.assertEqual({'selection': 'larger'}, larger['with'])
        self.assertIn("format('{0}-', inputs.selection)", required['concurrency']['group'])
        job = required['jobs']['ci']
        self.assertEqual("${{ inputs.selection == 'larger' && '-larger' || '' }}", job['env']['LEGION_REPORT_SUFFIX'])
        self.assertEqual('bazel-bep${{ env.LEGION_REPORT_SUFFIX }}', job['steps'][-1]['with']['name'])
        for name in ('Build and test', 'Record failed targets and how Bazel ended'):
            step, = [step for step in job['steps'] if step.get('name') == name]
            self.assertIn('$GITHUB_JOB${LEGION_REPORT_SUFFIX:-}', step['run'])
        self.assertIn("github.event_name == 'pull_request' && inputs.selection != 'affected' && (inputs.selection || 'required')",
                      job['env']['LEGION_PACKAGE_TESTS'])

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

    MIGRATION_CHECKS = ('//packages/envoy:edited_migrations', '//packages/envoy:squawk_migrations')
    DOCS_SITE_CHECKS = ('//docs/site:typecheck', '//docs/site:build')
    STORE_TEST = '//packages/envoy/internal/cipher/store:store_test'

    def test_migration_only_change_requires_both_migration_checks(self):
        labels, _ = self.select_in_workflow()
        self.assert_runs(labels, (*self.MIGRATION_CHECKS, self.STORE_TEST), skips=self.DOCS_SITE_CHECKS)

    def test_migration_checks_already_selected_by_the_package_run_once(self):
        labels, _ = self.select_in_workflow(change_envoy=True)
        self.assert_runs(labels, (*self.MIGRATION_CHECKS, self.STORE_TEST), skips=self.DOCS_SITE_CHECKS)

    def test_the_docs_site_checks_run_with_the_build_service(self):
        labels, _ = self.select_in_workflow(secret='a secret value', token=True)
        self.assert_runs(labels, (*self.MIGRATION_CHECKS, *self.DOCS_SITE_CHECKS, self.STORE_TEST))

    def test_the_docs_site_checks_need_the_build_service_secret(self):
        labels, _ = self.select_in_workflow(token=True)
        self.assert_runs(labels, (*self.MIGRATION_CHECKS, self.STORE_TEST), skips=self.DOCS_SITE_CHECKS)

    def test_the_docs_site_checks_need_an_oidc_token(self):
        labels, _ = self.select_in_workflow(secret='a secret value')
        self.assert_runs(labels, (*self.MIGRATION_CHECKS, self.STORE_TEST), skips=self.DOCS_SITE_CHECKS)

    def test_a_known_failure_on_main_omits_a_check_that_every_pull_request_runs(self):
        listed = ('//docs/site:build', '//packages/envoy:squawk_migrations')
        labels, stderr = self.select_in_workflow(secret='a secret value', token=True, base_failures=listed)
        self.assert_runs(labels, ('//packages/envoy:edited_migrations', '//docs/site:typecheck', self.STORE_TEST),
                         skips=listed)
        for label in listed:
            self.assertIn(f'Omitted from required check (fails on main): {label}\n', stderr)

    def test_a_change_that_only_adds_such_a_check_to_known_failures_omits_it(self):
        labels, stderr = self.select_in_workflow(secret='a secret value', token=True, edit_migration=False,
                                                 head_failures=('//docs/site:build',))
        self.assert_runs(labels, (*self.MIGRATION_CHECKS, '//docs/site:typecheck'), skips=('//docs/site:build',))
        self.assertIn('Omitted from required check (this change only adds it to KNOWN_FAILURES): //docs/site:build\n',
                      stderr)

    def test_a_change_that_lists_such_a_check_and_changes_more_still_runs_it(self):
        listed = ('//docs/site:build', '//packages/envoy:edited_migrations', self.STORE_TEST)
        labels, stderr = self.select_in_workflow(change_envoy=True, secret='a secret value', token=True,
                                                 head_failures=listed)
        self.assert_runs(labels, (*self.MIGRATION_CHECKS, *self.DOCS_SITE_CHECKS, self.STORE_TEST))
        self.assertNotIn('Omitted from required check', stderr)

    def test_a_selector_change_beyond_known_failures_still_runs_such_a_check(self):
        selector = selector_text('//docs/site:build', always_required=True) + 'BEYOND_KNOWN_FAILURES = True\n'
        labels, stderr = self.select_in_workflow(secret='a secret value', token=True, edit_migration=False,
                                                 head_selector=selector)
        self.assert_runs(labels, (*self.MIGRATION_CHECKS, *self.DOCS_SITE_CHECKS))
        self.assertNotIn('Omitted from required check', stderr)

    def test_a_change_that_only_lists_another_test_still_runs_it(self):
        labels, stderr = self.select_in_workflow(edit_migration=False, head_failures=('//:unit',),
                                                 test_rows='sh_test rule //:unit\n')
        self.assert_runs(labels, ('//:unit', *self.MIGRATION_CHECKS))
        self.assertNotIn('Omitted from required check', stderr)

    def test_a_change_that_also_removes_a_listed_check_keeps_the_bases_list(self):
        old, new = self.MIGRATION_CHECKS
        labels, stderr = self.select_in_workflow(edit_migration=False, base_failures=(old,),
                                                 head_selector=selector_text('//scripts:known_failure', new,
                                                                             always_required=True))
        self.assert_runs(labels, (new,), skips=(old,))
        self.assertIn(f'Omitted from required check (fails on main): {old}\n', stderr)
        self.assertNotIn('this change only adds', stderr)

    def test_a_changed_list_that_the_selector_cannot_read_stops_the_selection(self):
        selector = assigned(selector_text('//scripts:known_failure', always_required=True), 'KNOWN_FAILURES',
                            "set(['//scripts:known_failure', '//docs/site:build'])")
        labels, stderr = self.select_in_workflow(secret='a secret value', token=True, edit_migration=False,
                                                 head_selector=selector)
        self.assertIsNone(labels)
        self.assertIn('KNOWN_FAILURES', stderr)

    def test_a_changed_list_with_values_stops_the_selection(self):
        selector = assigned(selector_text('//scripts:known_failure', always_required=True), 'KNOWN_FAILURES',
                            "{'//scripts:known_failure': 'fails', '//docs/site:build': 'fails on main'}")
        labels, stderr = self.select_in_workflow(secret='a secret value', token=True, edit_migration=False,
                                                 head_selector=selector)
        self.assertIsNone(labels)
        self.assertIn('KNOWN_FAILURES', stderr)

    def test_a_selector_change_beyond_known_failures_needs_no_literal_list(self):
        selector = assigned(selector_text('//scripts:known_failure', always_required=True), 'KNOWN_FAILURES',
                            "frozenset({'//scripts:known_failure', '//docs/site:build'})")
        labels, stderr = self.select_in_workflow(secret='a secret value', token=True, edit_migration=False,
                                                 head_selector=selector + 'BEYOND_KNOWN_FAILURES = True\n')
        self.assert_runs(labels, (*self.MIGRATION_CHECKS, *self.DOCS_SITE_CHECKS))
        self.assertNotIn('Omitted from required check', stderr)

    def test_the_selectors_own_known_failures_stay_readable_without_running_it(self):
        selector = runpy.run_path(str(SCRIPT))
        self.assertEqual(set(selector['KNOWN_FAILURES']), selector['listed_failures'](ast.parse(SCRIPT.read_bytes())))

    def test_a_scripts_check_that_related_tests_does_not_name_stops_the_selection(self):
        related = runpy.run_path(str(SCRIPT))['related_targets']
        with self.assertRaises(SystemExit) as stop:
            related(set(), {'scripts': '100644'}, {'dispatch_broker_role_test', 'unnamed_test'})
        self.assertIn('unnamed_test', str(stop.exception.code))

    def test_the_known_failures_reader_reads_the_selectors_own_form_without_running_it(self):
        listed = runpy.run_path(str(SCRIPT))['listed_failures']
        source = "raise SystemExit('the reader ran the file')\n" + selector_text('//docs/site:build', '//a:listed')
        self.assertEqual({'//docs/site:build', '//a:listed'}, listed(ast.parse(source.encode())))

    def test_the_known_failures_reader_takes_the_last_assignment_with_a_value(self):
        listed = runpy.run_path(str(SCRIPT))['listed_failures']
        source = ("# -*- coding: latin-1 -*-\nNOTE = '\xe9'\nKNOWN_FAILURES = {'//a:first'}\n"
                  "KNOWN_FAILURES: set[str] = {'//a:second'}\nKNOWN_FAILURES: set[str]\n").encode('latin-1')
        self.assertEqual({'//a:second'}, listed(ast.parse(source)))
        self.assertEqual(set(), listed(ast.parse(b'KNOWN_FAILURES = {}\n')))
        self.assertEqual(set(), listed(ast.parse(b'OTHER = 1\n')))

    def assert_runs(self, labels, runs, skips=()):
        for label in runs:
            self.assertEqual(1, labels.count(label), (label, labels))
        for label in skips:
            self.assertNotIn(label, labels)

    def select_in_workflow(self, *, change_envoy=False, edit_migration=True, secret='', token=False, base_failures=(),
                           head_failures=None, head_selector=None, test_rows=''):
        self.write('.github/scripts/ci-package-parts.py', SCRIPT.with_name('ci-package-parts.py').read_text())
        base_selector = selector_text('//scripts:known_failure', *base_failures, always_required=True)
        self.write('.github/scripts/ci-required.py', base_selector)
        store = 'packages/envoy/internal/cipher/store'
        migration = f'{store}/migrations/0037_pod_carry_launcher.up.sql'
        self.write('packages/envoy/BUILD.bazel')
        checks = self.MIGRATION_CHECKS + (self.DOCS_SITE_CHECKS if secret and token else ())
        listed = sorted({label[2:].partition(':')[0] for label in base_failures if label in checks})
        if 'docs/site' in listed:
            self.write('docs/site/BUILD.bazel')
        self.write(f'{store}/BUILD.bazel')
        self.write(migration, 'SELECT 1;\n')
        self.base = self.commit()
        if edit_migration:
            self.write(migration, '-- edited\nSELECT 1;\n')
        if head_failures is not None:
            head_selector = selector_text('//scripts:known_failure', *base_failures, *head_failures,
                                          always_required=True)
        if head_selector is not None:
            self.write('.github/scripts/ci-required.py', head_selector)
        rows = f'source file //{store}:BUILD.bazel\ngo_test rule //{store}:store_test\n' if edit_migration else ''
        if head_selector is not None:
            rows += 'source file //:BUILD.bazel\n'
        if change_envoy:
            self.write('packages/envoy/README.md')
            rows += ('source file //packages/envoy:BUILD.bazel\n'
                     'sh_test rule //packages/envoy:edited_migrations\n'
                     'sh_test rule //packages/envoy:squawk_migrations\n')
        if 'docs/site' in listed and (edit_migration or change_envoy):
            rows += 'source file //docs/site:BUILD.bazel\n'
        rows += test_rows
        head = self.commit()
        self.write('.github/scripts/ci-required.py', base_selector)
        self.comparison(rows)
        self.results(rows)
        self.results(''.join(f'source file //{package}:BUILD.bazel\n' + ''.join(
            f'sh_test rule {label}\n' for label in checks if label.startswith(f'//{package}:')) for package in listed),
            path='present')
        steps = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']['ci']['steps']
        select, = [step for step in steps if step.get('id') == 'affected']
        runner = self.root / 'runner'
        runner.mkdir()
        self.write(SELECT_STEP_SCRIPT, (REPO / SELECT_STEP_SCRIPT).read_text())
        build_service = github_value(select['env']['LEGION_BUILD_SERVICE'], {'secrets': {'BUILD_SERVICE': secret}})
        self.assertIsInstance(build_service, bool, select['env']['LEGION_BUILD_SERVICE'])
        env = {name: value for name, value in self.env.items()
               if name not in ('ACTIONS_ID_TOKEN_REQUEST_URL', 'LEGION_BUILD_SERVICE')}
        env.update(LEGION_PACKAGE_TESTS='required', LEGION_PACKAGE_PARTS='', LEGION_PLAN_RESULT='success',
                   LEGION_PART_RESULT='skipped', LEGION_BUILD_SERVICE=str(build_service).lower(),
                   RUNNER_TEMP=str(runner), GITHUB_ENV=str(runner / 'env'), LEGION_BASE_SHA=self.base, TESTED_SHA=head)
        if token:
            env['ACTIONS_ID_TOKEN_REQUEST_URL'] = 'https://token.invalid'
        result = subprocess.run(['bash', '-c', select['run']], cwd=self.root, text=True, capture_output=True, env=env)
        if result.returncode:
            self.assertEqual('', (runner / 'env').read_text() if (runner / 'env').exists() else '')
            return None, result.stderr
        return (runner / 'affected-targets.txt').read_text().splitlines(), result.stderr

    def test_workflow_uses_only_the_base_selector_and_marks_only_success(self):
        self.write('.github/scripts/ci-package-parts.py', SCRIPT.with_name('ci-package-parts.py').read_text())
        self.write('zeta/BUILD.bazel')
        self.base = self.commit()
        steps = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']['ci']['steps']
        select, = [step for step in steps if step.get('name') == 'Select affected targets with bazel-diff']
        self.write('.github/scripts/ci-required.py', 'print("//:candidate")')
        self.write('.github/scripts/ci-larger-parts.py', SCRIPT.with_name('ci-larger-parts.py').read_text())
        self.write('zeta/change')
        head = self.commit()
        rows = ('source file //:BUILD.bazel\nsh_test rule //:trusted\n'
                'source file //zeta:BUILD.bazel\nsh_test rule //zeta:trusted\n')
        self.comparison(rows)
        self.results(rows)
        self.results('source file //scripts:BUILD\n', path='.git/proof-targets')
        self.env['SCRIPT_PACKAGE_QUERY_LOG'] = 'script-package-query'
        runner = self.root / 'runner'
        runner.mkdir()
        self.write(SELECT_STEP_SCRIPT, (REPO / SELECT_STEP_SCRIPT).read_text())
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
                                             RUNNER_TEMP=str(runner), GITHUB_ENV=str(environment), BEP_DIR=str(runner),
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
