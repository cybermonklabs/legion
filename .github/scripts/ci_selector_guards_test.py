import ast
import contextlib
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch


SCRIPT = Path(__file__).absolute().with_name('ci-required.py')
REPO = SCRIPT.parents[2]
SELECT_STEP_SCRIPT = '.github/scripts/ci-steps/select-affected-targets.sh'
QUERY_BAZEL = '#!' + sys.executable + r'''
import json
import re
import shlex
import sys
from pathlib import Path

rules = json.loads(Path(__file__).with_name('bazel-rules.json').read_text())
Path('query').write_text('\n'.join(sys.argv[1:]) + '\n')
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
    if label in shlex.split(pool) and sizes in sys.argv[-1].replace('attr("size",', 'attr(size,') and found.is_file() and found.read_text().strip():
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
                     'LEGION_CI_BAZELRC', 'LEGION_BUILD_SERVICE', 'BUILD_SERVICE',
                     'ACTIONS_ID_TOKEN_REQUEST_URL', 'ACTIONS_ID_TOKEN_REQUEST_TOKEN'):
            self.env.pop(name, None)
        self.git('init', '-q')
        self.git('config', 'user.email', 'test@example.com')
        self.git('config', 'user.name', 'test')
        self.write('bazel', r'''#!/bin/sh
set -eu
for argument; do
    case "$argument" in --query_file=*) set -- "$@" "$(cat "${argument#*=}")" ;; esac
done
if [ -n "${BAZEL_REJECT_PACKAGE:-}" ]; then
    for argument; do
        if [ "$argument" = "--client_cwd=$PWD/$BAZEL_REJECT_PACKAGE" ]; then
            printf '%s\n' "$@" > rejected-query
            printf '%s\n' 'ERROR: invalid package reported by Bazel' >&2
            exit 7
        fi
    done
fi
case " $* " in
    *" info output_base "*|*" dump "*)
        output="$PWD/.git/bazel-output"
        if [ ! -d .git ]; then output="$(git rev-parse --absolute-git-dir)/bazel-output"; fi
        server="$output/server"
        mkdir -p "$server"
        if [ ! -f "$server/server.pid.txt" ]; then
            printf '%s\n' 42 > "$server/server.pid.txt"
            printf '%s\n' 1 > "$server/server.starttime"
        fi
        case " $* " in *" info output_base "*) printf '%s\n' "$output"; exit 0 ;; esac
        fixture=$(git rev-parse --git-common-dir)
        if [ -f "$fixture/repository-dump-trace" ]; then printf '%s\n' "$PWD" >> "$fixture/repository-dump-trace"; fi
        if [ -f "$fixture/repository-dump" ]; then
            cat "$fixture/repository-dump"
        else
            for input in "$fixture/child-proof-deps" .git/proof-loads; do
                if [ -f "$input" ]; then
                    awk -F'//' '/^@@[^/]+\/\// {
                        print "BZLMOD_REPO_RULE:" $1 "\n  Group 1:\n    PRECOMPUTED:starlark_semantics"
                        print "  Group 2:\n    MODULE_FILE:Key[moduleKey=<root>]"
                    }' "$input"
                fi
            done
        fi
        exit 0
        ;;
    *' query '*' --config=remote '*)
        if [ "${BAZEL_BUILD_ONLY_REMOTE:-}" = 1 ]; then
            printf '%s\n' "ERROR: Config value 'remote' is not defined in any .rc file" >&2
            exit 2
        fi
        ;;
esac
config=ci
case " $* " in *" --config=remote "*) config=remote ;; esac
case " $* " in
    *" --output=transitions "*)
        if [ -n "${BAZEL_RC_PROBE_LOG:-}" ]; then printf '%s\n' "$@" > "$BAZEL_RC_PROBE_LOG"; fi
        fixture=$(git rev-parse --git-common-dir)
        if [ -f "$fixture/$config-launcher" ]; then
            printf '  :run_under_target_config#%s#(TestTrimmingTransition) -> fixture\n' \
                "$(cat "$fixture/$config-launcher")"
        fi
        exit 0
        ;;
esac
if [ "$1" = --client_debug ]; then
    if [ -n "${BAZEL_RC_PROBE_LOG:-}" ]; then printf '%s\n' "$@" > "$BAZEL_RC_PROBE_LOG"; fi
    fixture=$(git rev-parse --git-common-dir)
    for argument; do
        case "$argument" in
            --bazelrc=*) printf '[INFO] Parsing the RcFile %s\n' "${argument#*=}" >&2 ;;
        esac
    done
    if [ -f "$fixture/ci-rc-paths" ]; then
        while IFS= read -r path; do
            if [ -f "$path" ]; then printf '[INFO] Parsing the RcFile %s/%s\n' "$PWD" "$path" >&2; fi
        done < "$fixture/ci-rc-paths"
    fi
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
        *'"//pkg:*"'*|*'//scripts:child_adoption_test'*'rdeps($graph,'*|\
        *'kind("source file", deps(set("//scripts:child_adoption_test")))'*)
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
    *'deps(set("//scripts:'*|*'loadfiles('*) output=dependency-query ;;
    *'set(//scripts:*)'*|*'set("//scripts:*")'*) output=${SCRIPT_PACKAGE_QUERY_LOG:-query} ;;
    *) output=query ;;
esac
printf "%s\n" "$@" > "$output"
emit() {
    rows=$(cat "$1")
    if [ -n "$rows" ]; then printf '%s\n' "$rows"; fi
}
case "$*" in
    *'let held = '*) ./rule-bazel "$@" ;;
    *'attr(size,'*|*'attr("size",'*)
        case "$*" in
            *'set(//scripts:*)'*|*'set("//scripts:*")'*)
                if [ -f .git/proof-targets ]; then
                    emit .git/proof-targets
                    exit "${STATUS:-0}"
                fi
                ;;
            *'set("//...:*")'*)
                fixture=$(git rev-parse --git-common-dir)
                if [ -f "$fixture/shadowed-build-candidates" ]; then
                    emit "$fixture/shadowed-build-candidates"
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
                    for guard in check_go_mod_tidy check_go_modules_listed check_go_pins check_go_work_sum; do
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
    *'kind(".* rule$", $pool)'*)
        case "$*" in
            *--client_cwd=*) emit quoted-present ;;
            *) emit present ;;
        esac
        ;;
    *'rdeps($graph,'*)
        fixture=$(git rev-parse --git-common-dir)
        launcher=''
        if [ -f "$fixture/$config-launcher" ]; then launcher=$(cat "$fixture/$config-launcher"); fi
        case "$launcher $*" in
            '//pkg:ci_runner '*'//pkg:launcher\.sh'*|'//pkg:other_runner '*'//pkg:other\.sh'*|\
            '@launcher_repo//pkg:remote '*'\+//pkg:remote\-input\.txt'*|\
            '@launcher_repo//:remote '*'\+//:remote\-input\.txt'*)
                for proof in child_adoption_test composed_workflows_test; do
                    case "$*" in *"//scripts:$proof"*) printf '%s\n' "//scripts:$proof" ;; esac
                done
                ;;
            *'//pkg:configured_active\.txt'*|*' query '*'//pkg:configured_inactive\.txt'*)
                case "$*" in *'//scripts:child_adoption_test'*) printf '%s\n' '//scripts:child_adoption_test' ;; esac
                ;;
            *'//pkg:declared_test'*'//pkg:BUILD'*|*'//scripts:ordinary_cross_package_test'*'//pkg:BUILD'*)
                if [ -f "$fixture/shadowed-build-users" ]; then cat "$fixture/shadowed-build-users"; fi
                ;;
            *)
                candidates=${*#*'let proofs = '}
                candidates=${candidates%%' in let graph = '*}
                for result in proof-results .git/proof-results; do
                    if [ ! -f "$result" ]; then continue; fi
                    while IFS= read -r label || [ -n "$label" ]; do
                        case "$candidates" in *"\"$label\""*) printf '%s\n' "$label" ;; esac
                    done < "$result"
                    break
                done
                ;;
        esac
        ;;
    *'loadfiles(deps(//scripts:child_adoption_test))'*|*'loadfiles(deps(set("//scripts:child_adoption_test")))'*)
        if [ -f proof-loads ]; then cat proof-loads; fi
        if [ -f .git/proof-loads ]; then cat .git/proof-loads; fi
        if [ -f .git/unconfigured-proof-loads ]; then cat .git/unconfigured-proof-loads; fi
        ;;
    *'loadfiles(deps(//scripts:'*|*'loadfiles(deps(set("//scripts:'*)
        ;;
    *'loadfiles(set('*'"//scripts:child_adoption_test"'*)
        if [ -f proof-loads ]; then cat proof-loads; fi
        if [ -f .git/proof-loads ]; then cat .git/proof-loads; fi
        ;;
    *'loadfiles(set('*'"//scripts:composed_workflows_test"'*)
        ;;
    *'kind("source file", deps(set("//scripts:child_adoption_test")))'*)
        fixture=$(git rev-parse --git-common-dir)
        if [ -f "$fixture/child-proof-sources" ]; then emit "$fixture/child-proof-sources"; fi
        ;;
    *'kind("source file", deps(set("//scripts:composed_workflows_test")))'*)
        ;;
    *'deps(set("//scripts:child_adoption_test"))'*)
        printf '%s\n' '//scripts:child_adoption_test'
        fixture=$(git rev-parse --git-common-dir)
        if [ -f "$fixture/child-proof-sources" ]; then emit "$fixture/child-proof-sources"; fi
        if [ -f "$fixture/child-proof-deps" ]; then emit "$fixture/child-proof-deps"; fi
        ;;
    *'deps(set("//scripts:composed_workflows_test"))'*)
        printf '%s\n' '//scripts:composed_workflows_test'
        ;;
    *) exit 2 ;;
esac
exit "$status"
''')
        (self.root / 'bazel').chmod(0o755)
        self.write_selector()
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

    def write_selector(self, *, known_failures=('//scripts:known_failure',), demotion_exceptions=()):
        self.write('.github/scripts/ci-required.py',
                   selector_text(*known_failures, demotion_exceptions=demotion_exceptions))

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
        probe = self.root / 'rc-probe'
        comparison_probe = workspace / probe.name
        self.env['BAZEL_RC_PROBE_LOG'] = probe.name
        self.write('impacted.txt', '//pkg:a_test\n')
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
                for entry in ('larger', 'launcher-change'):
                    with self.subTest(entry=entry):
                        probe.unlink(missing_ok=True)
                        if entry == 'larger':
                            comparison_probe.unlink(missing_ok=True)
                            self.select(head, rows, mode=('larger',))
                            self.assertNotIn('--host_jvm_args=-Xmx8g', comparison_probe.read_text().splitlines())
                        else:
                            result = subprocess.run(
                                [sys.executable, '-I', workspace / '.github/scripts/ci-selection-inputs.py',
                                 entry, head, 'impacted.txt'],
                                env=self.env, cwd=self.root, capture_output=True, text=True,
                            )
                            self.assertEqual((0, ''), (result.returncode, result.stdout), result.stderr)
                        startup_args = [arg for arg in probe.read_text().splitlines() if arg.startswith('--host_jvm_args=')]
                        self.assertEqual(startup, startup_args)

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


class ApiDocumentTest(RequiredFixture):
    contracts = 'packages/contracts'
    route = contracts + '/schemas/dispatch-openapi-v2/paths/%2Fapi%2Fv2%2Fissues.json'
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
        self.write('packages/envoy-client/BUILD.bazel', 'sh_test(data = ["//packages/contracts:api_generated"])')
        self.write(self.route, '{"get": {"summary": "old"}, "post": {}}')
        self.write('rule-bazel', RULE_BAZEL)
        (self.root / 'rule-bazel').chmod(0o755)
        client = '//packages/envoy-client:'
        documents, generated = '//packages/contracts:api_documents', '//packages/contracts:api_generated'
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

    def test_a_removed_route_that_no_test_would_notice_fails_selection(self):
        self.write('rules.json', '{}')
        rows = self.rows([self.contracts, *self.packages])
        self.results(rows, path=self.workspace / 'results')
        self.assertIn('No small test holds the API documents',
                      self.select(self.change(self.route, None), rows, fails=True).stderr)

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
        inputs = runpy.run_path(str(SCRIPT))['changed_inputs']
        build = 'filegroup(name = "api_documents", srcs = ["{}"])\nfilegroup(name = "other", srcs = ["{}"])\n'
        self.base = self.change(self.contracts + '/BUILD.bazel', build.format('a', 'a'))
        for documents, other, changed in (('b', 'a', True), ('a', 'b', False)):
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
        self.assertIn('attr("size", "^medium$"', query)
        self.assertIn(f'set("//{package}:*")', query)

    def test_medium_filters_daemon_proofs_by_configured_inputs(self):
        child = '//scripts:child_adoption_test'
        composed = '//scripts:composed_workflows_test'
        proof_rows = f'source file //scripts:BUILD\nsh_test rule {child}\nsh_test rule {composed}\n'
        self.comparison('')
        self.results(proof_rows, path='.git/proof-targets')
        for path, rows, expected in (
                ('packages/daemon/sub/BUILD.bazel', 'source file //packages/daemon/sub:BUILD.bazel\n',
                 [child, composed]),
                ('scripts/e2e/child-adoption.sh', proof_rows, [child]),
                ('pkg/unrelated.txt', 'source file //pkg:BUILD.bazel\n', [])):
            with self.subTest(path=path):
                self.git('reset', '--hard', self.base)
                self.write(path, '# changed\n')
                self.write('.git/proof-results', '\n'.join(expected))
                result = self.select(self.commit(path), rows, mode=('medium',))
                self.assertEqual(expected, result.stdout.splitlines())
                if expected:
                    self.assertEqual('cquery', (self.root / 'proof-query').read_text().splitlines()[0])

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

    def test_test_rule_inventory_covers_each_query_scope(self):
        package = '''fixtures/odd"'name'''
        self.write(f'{package}/BUILD.bazel')
        ordinary = '//pkg:ordinary_test'
        test = f'//{package}:manual_test'
        group = f'//{package}:group'
        rows = f'source file //pkg:BUILD.bazel\nsh_test rule {ordinary}\n'
        self.results(rows)
        self.results(rows, path='present')
        self.results(f'source file //{package}:BUILD.bazel\nsh_test rule {test}\nfilegroup rule {group}\n',
                     tags={test: ['manual']}, path='quoted-present')
        self.results(f'source file //{package}:BUILD.bazel\nsh_test rule {test}\n',
                     tags={test: ['manual']}, path='quoted-results')
        query_labels = runpy.run_path(str(SCRIPT))['query_labels']
        with patch.dict(os.environ, self.env, clear=True):
            packages = {'pkg', package}
            self.assertEqual({ordinary, test}, query_labels(packages, 'test rules', cwd=self.root))
            self.assertEqual({ordinary, test, group}, query_labels(packages, 'rules', cwd=self.root))

    def test_invalid_package_names_stop_with_bazels_error(self):
        self.comparison('source file //pkg:BUILD.bazel\n')
        for package in ('pkg/bad:package', 'pkg/...'):
            path = package + '/BUILD'
            self.write(path)
            head = self.commit(path)
            with patch.dict(self.env, BAZEL_REJECT_PACKAGE=package):
                for mode in ('required', 'larger'):
                    with self.subTest(package=package, mode=mode):
                        (self.root / 'rejected-query').unlink(missing_ok=True)
                        result = self.select(head, fails=True, mode=(mode,))
                        self.assertIn('ERROR: invalid package reported by Bazel', result.stderr)
                        self.assertIn('set(":*")', (self.root / 'rejected-query').read_text())
            self.git('reset', '--hard', self.base)

    def test_symlink_build_file_never_reaches_query(self):
        workspace = self.comparison('')
        (self.root / 'pkg/BUILD.bazel').unlink()
        (self.root / 'pkg/BUILD.bazel').symlink_to('../BUILD.bazel')
        result = self.select(self.commit('pkg/BUILD.bazel'), fails=True)
        self.assertIn('No regular BUILD file owns', result.stderr)
        self.assertFalse((self.root / 'query').exists())
        self.assertFalse((workspace / 'query').exists())

    def test_larger_keeps_an_eligible_proof_when_bazel_cannot_read_configuration(self):
        workspace = self.comparison('')
        self.write('pkg/new')
        head = self.commit('pkg/new')
        build = 'source file //pkg:BUILD.bazel\n'
        proof = '//scripts:child_adoption_test'
        self.results(f'source file //scripts:BUILD\nsh_test rule {proof}\n', path='.git/proof-targets')

        self.env['LEGION_TARGET_BAZEL'] = '/bin/false'
        result = self.select(head, build, mode=('larger',))
        self.assertEqual([proof], result.stdout.splitlines())
        self.assertIn('Cannot follow shared Bazel inputs:', result.stderr)

        self.env['LEGION_TARGET_BAZEL'] = str(workspace / 'bazel')
        result = self.select(head, build, mode=('larger',))
        self.assertEqual([], result.stdout.splitlines())
        self.assertNotIn('Cannot follow shared Bazel inputs:', result.stderr)

    def test_larger_selects_workspace_guards_for_dockerfile_changes(self):
        self.comparison('')
        self.env['WORKSPACE_GUARD_SIZE'] = 'medium'
        proofs = ['//scripts:child_adoption_test', '//scripts:composed_workflows_test']
        self.results('source file //scripts:BUILD\n' + '\n'.join(f'sh_test rule {label}' for label in proofs),
                     path='.git/proof-targets')
        self.write('Dockerfile', 'FROM scratch\n')
        head = self.commit('Dockerfile')
        result = self.select(head, 'source file //:BUILD.bazel\n', mode=('larger',))
        self.assertEqual([
            '//bazel/go:check_go_modules_listed',
            '//bazel/go:check_go_pins',
            '//bazel/go:check_go_work_sum',
            *proofs,
        ], result.stdout.splitlines())

    def test_larger_selects_both_proofs_for_root_go_work_changes(self):
        rows = 'source file //:BUILD.bazel\n'
        proofs = ['//scripts:child_adoption_test', '//scripts:composed_workflows_test']
        self.results('source file //scripts:BUILD\n' + '\n'.join(f'sh_test rule {label}' for label in proofs),
                     path='.git/proof-targets')
        workspace = self.comparison(rows)
        for path, expected in (('go.work', proofs), ('other/go.work', [])):
            for operation, contents in (('add', 'go 1.27.5\n'), ('change', 'go 1.27.6\n'), ('delete', None)):
                with self.subTest(path=path, operation=operation):
                    if contents is None:
                        (self.root / path).unlink()
                    else:
                        self.write(path, contents)
                    head = self.commit(path)
                    result = self.select(head, rows, mode=('larger',))
                    self.git('-C', str(workspace), 'checkout', '-q', '--detach', head)
                    self.base = head
                    self.assertEqual(expected, result.stdout.splitlines(), result.stderr)
                    self.assertNotIn('Cannot follow shared Bazel inputs:', result.stderr)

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

    def test_larger_uses_only_the_configured_select_branch(self):
        child = '//scripts:child_adoption_test'
        active, inactive = ('pkg/configured_active.txt', 'pkg/configured_inactive.txt')
        for path in (active, inactive):
            self.write(path)
        self.base = self.commit()
        self.comparison('source file //pkg:BUILD.bazel\n')
        self.results(f'source file //scripts:BUILD\nsh_test rule {child}\n', path='.git/proof-targets')
        for path, expected in ((active, [child]), (inactive, [])):
            with self.subTest(path=path):
                self.git('reset', '--hard', self.base)
                self.write(path, 'changed\n')
                result = self.select(self.commit(path), 'source file //pkg:BUILD.bazel\n', mode=('larger',))
                self.assertEqual(expected, result.stdout.splitlines())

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
        names = ('plus+name', 'at@name', 'version...name', 'é')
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
                                  '//fixtures/version...name:local_test', '//fixtures/é:local_test'],
                                 result.stdout.splitlines())
                query = (self.root / 'query').read_text()
                self.assertIn('set("//fixtures/at@name:*" "//fixtures/plus+name:*" '
                              '"//fixtures/version...name:*" "//fixtures/é:*")', query)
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
        self.write('.git/ci-launcher', '//pkg:ci_runner\n')
        self.write('pkg/launcher.sh', '# edited\n')
        self.assert_larger_keeps_both_proofs(self.commit('pkg/launcher.sh'), 'source file //pkg:BUILD.bazel\n')
        self.git('reset', '--hard', self.base)
        self.write('pkg/other.sh', '# edited\n')
        self.assertEqual('', self.select(self.commit('pkg/other.sh'), 'source file //pkg:BUILD.bazel\n',
                                         mode=('larger',)).stdout)

    def test_larger_follows_a_launcher_in_a_local_repo_only_for_its_inputs(self):
        package = 'launcher-repository/pkg'
        self.write('MODULE.bazel', 'module(name = "fixture")\n'
                   'bazel_dep(name = "launcher_repo", version = "1.0")\n'
                   'local_path_override(module_name = "launcher_repo", path = "launcher-repository")\n')
        self.write('launcher-repository/MODULE.bazel', 'module(name = "launcher_repo", version = "1.0")\n')
        self.write(package + '/BUILD.bazel')
        self.write(package + '/remote-input.txt')
        self.write(package + '/unrelated.txt')
        self.base = self.commit()
        external = self.root / '.git/bazel-output/external'
        external.mkdir(parents=True)
        (external / 'launcher_repo+').symlink_to(self.root / 'launcher-repository', target_is_directory=True)
        self.write('.git/ci-launcher', '@launcher_repo//pkg:remote\n')
        rows = f'source file //{package}:BUILD.bazel\n'
        self.write(package + '/remote-input.txt', 'changed launcher input\n')
        self.assert_larger_keeps_both_proofs(self.commit(package + '/remote-input.txt'), rows)
        self.assertIn(r'@@launcher_repo\+//pkg:remote\-input\.txt', (self.root / 'proof-query').read_text())
        self.git('reset', '--hard', self.base)
        self.write(package + '/unrelated.txt', 'an unrelated edit\n')
        self.assertEqual('', self.select(self.commit(package + '/unrelated.txt'), rows, mode=('larger',)).stdout)

    def test_larger_follows_a_new_local_repository_with_a_generated_build(self):
        self.write('vendor/runner/remote-input.txt')
        self.write('vendor/runner/unrelated.txt')
        self.base = self.commit()
        external = self.root / '.git/bazel-output/external/launcher_repo+'
        external.mkdir(parents=True)
        (external / 'BUILD.bazel').write_text('exports_files(["remote-input.txt"])\n')
        for name in ('remote-input.txt', 'unrelated.txt'):
            (external / name).symlink_to(self.root / 'vendor/runner' / name)
        self.write('.git/ci-launcher', '@launcher_repo//:remote\n')
        self.write('vendor/runner/remote-input.txt', 'changed launcher input\n')
        self.assert_larger_keeps_both_proofs(self.commit('vendor/runner/remote-input.txt'),
                                            'source file //:BUILD.bazel\n')
        self.git('reset', '--hard', self.base)
        self.write('vendor/runner/unrelated.txt', 'an unrelated edit\n')
        self.assertEqual('', self.select(self.commit('vendor/runner/unrelated.txt'), 'source file //:BUILD.bazel\n',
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
        self.write('.git/ci-launcher', selected + '\n')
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
        self.assertTrue(query.startswith('cquery\n'))
        self.assertIn('set("//scripts:child_adoption_test" "//scripts:composed_workflows_test")', query)
        self.assertIn('--config=ci\n', query)

    def test_larger_uses_the_active_remote_test_launcher(self):
        self.launcher_fixture(separate_option=True)
        with (self.root / '.bazelrc').open('a') as rc:
            rc.write('test:remote --run_under=//pkg:ci_runner\n')
        self.base = self.commit('.bazelrc')
        self.write('.git/remote-launcher', '//pkg:ci_runner\n')
        self.write('pkg/launcher.sh', '# edited\n')
        head = self.commit('pkg/launcher.sh')
        rows = 'source file //pkg:BUILD.bazel'
        self.env['LEGION_BUILD_SERVICE'] = 'true'
        for tested, url, token in (('false', 'https://oidc.example.test', 'token'),
                                   ('true', '', 'token'), ('true', 'https://oidc.example.test', '')):
            with self.subTest(tested=tested, url=url, has_token=bool(token)):
                self.env.update(LEGION_TESTED_BUILD_SERVICE=tested, ACTIONS_ID_TOKEN_REQUEST_URL=url,
                                ACTIONS_ID_TOKEN_REQUEST_TOKEN=token)
                self.assertEqual('', self.select(head, rows, mode=('larger',)).stdout)
                self.assertNotIn('--config=remote\n', (self.root / 'proof-query').read_text())
        self.env.update(LEGION_TESTED_BUILD_SERVICE='true', ACTIONS_ID_TOKEN_REQUEST_URL='https://oidc.example.test',
                        ACTIONS_ID_TOKEN_REQUEST_TOKEN='token')
        self.assert_larger_keeps_both_proofs(head, rows)
        self.assertIn('--config=remote\n', (self.root / 'proof-query').read_text())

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

    def test_a_shadowed_build_only_selects_tests_that_declare_it(self):
        declared = '//pkg:declared_test'
        rows = ('source file //pkg:BUILD.bazel\nsh_test rule //pkg:unrelated_test\n'
                f'sh_test rule {declared}\n')
        self.write('pkg/BUILD', '# Shadowed by BUILD.bazel.\n')
        self.base = self.commit('pkg/BUILD')
        self.comparison(rows)
        self.results(rows, path='.git/shadowed-build-candidates')
        self.write('pkg/BUILD', '# Edited source file.\n')
        head = self.commit('pkg/BUILD')
        for mode in ('medium', 'larger'):
            with self.subTest(mode=mode):
                self.write('.git/shadowed-build-users', declared + '\n')
                self.assertEqual([declared], self.select(head, rows, mode=(mode,)).stdout.splitlines())
                self.write('.git/shadowed-build-users', '')
                self.assertEqual([], self.select(head, rows, mode=(mode,)).stdout.splitlines())

    def test_a_shadowed_build_selects_its_user_in_another_package(self):
        declared = '//scripts:ordinary_cross_package_test'
        owner = 'source file //pkg:BUILD.bazel'
        elsewhere = f'source file //scripts:BUILD\nsh_test rule {declared}'
        self.write('pkg/BUILD', 'shadowed\n')
        self.base = self.commit('pkg/BUILD')
        self.comparison(owner)
        self.results(owner + '\n' + elsewhere, path='.git/shadowed-build-candidates')
        self.write('pkg/BUILD', 'updated source\n')
        head = self.commit('pkg/BUILD')
        for has_data in (True, False):
            self.write('.git/shadowed-build-users', declared + '\n' if has_data else '')
            for mode in ('medium', 'larger'):
                with self.subTest(has_data=has_data, mode=mode):
                    expected = [declared] if has_data else []
                    self.assertEqual(expected, self.select(head, owner, mode=(mode,)).stdout.splitlines())

    def test_a_proof_follows_the_tracked_target_of_its_source_symlink(self):
        self.write('private-data/input.txt', 'original\n')
        self.write('private-data/unrelated.txt', 'original\n')
        (self.root / 'link.txt').symlink_to('private-data/input.txt')
        self.base = self.commit('private-data', 'link.txt')
        self.comparison('')
        self.results('source file //scripts:BUILD\nsh_test rule //scripts:child_adoption_test',
                     path='.git/proof-targets')
        self.write('.git/child-proof-sources', '//:link.txt\n')
        rows = 'source file //:BUILD.bazel'
        for path, expected in (
            ('private-data/input.txt', ['//scripts:child_adoption_test']),
            ('private-data/unrelated.txt', []),
        ):
            self.git('reset', '--hard', self.base)
            self.write(path, 'changed\n')
            head = self.commit(path)
            for mode in ('medium', 'larger'):
                with self.subTest(path=path, mode=mode):
                    self.assertEqual(expected, self.select(head, rows, mode=(mode,)).stdout.splitlines())

    def test_a_proof_follows_the_tracked_target_of_its_starlark_load(self):
        self.write('private-data/config.txt', 'enabled = False\n')
        (self.root / 'config.bzl').symlink_to('private-data/config.txt')
        self.base = self.commit('private-data/config.txt', 'config.bzl')
        self.comparison('')
        child = '//scripts:child_adoption_test'
        self.results(f'source file //scripts:BUILD\nsh_test rule {child}', path='.git/proof-targets')
        self.write('.git/proof-loads', '//:config.bzl\n')
        self.write('private-data/config.txt', 'enabled = True\n')
        result = self.select(self.commit('private-data/config.txt'), 'source file //:BUILD.bazel', mode=('larger',))
        self.assertEqual([child], result.stdout.splitlines())

    def test_a_proof_follows_a_starlark_symlink_created_by_a_repository_rule(self):
        path = 'pkg/definition.txt'
        self.write(path, 'content = "before"\n')
        self.base = self.commit(path)
        self.comparison('')
        child = '//scripts:child_adoption_test'
        self.results(f'source file //scripts:BUILD\nsh_test rule {child}', path='.git/proof-targets')
        repository = '+_repo_rules+generated'
        load = self.root / f'.git/bazel-output/external/{repository}/definition.bzl'
        load.parent.mkdir(parents=True)
        load.symlink_to(self.root / path)
        self.write('.git/proof-loads', f'@@{repository}//:definition.bzl\n')
        self.write(path, 'content = "after"\n')
        with patch.dict(self.env, LEGION_TESTED_BUILD_SERVICE='true', BAZEL_BUILD_ONLY_REMOTE='1',
                        ACTIONS_ID_TOKEN_REQUEST_URL='https://oidc.example.test',
                        ACTIONS_ID_TOKEN_REQUEST_TOKEN='fixture-token'):
            result = self.select(self.commit(path), 'source file //pkg:BUILD.bazel', mode=('larger',))
        self.assertEqual([child], result.stdout.splitlines())

    def test_a_declared_source_symlink_outside_the_workspace_selects_both_proofs(self):
        (self.root / 'link.txt').symlink_to(os.devnull)
        self.base = self.commit('link.txt')
        self.comparison('')
        child, composed = '//scripts:child_adoption_test', '//scripts:composed_workflows_test'
        self.results(f'source file //scripts:BUILD\nsh_test rule {child}\nsh_test rule {composed}',
                     path='.git/proof-targets')
        self.write('.git/child-proof-sources', '//:link.txt\n')
        self.write('unrelated.txt', 'changed\n')
        result = self.select(self.commit('unrelated.txt'), 'source file //:BUILD.bazel', mode=('larger',))
        self.assertEqual([child, composed], result.stdout.splitlines())

    def test_a_proof_follows_a_recorded_input_to_its_external_repository(self):
        self.write('pkg/seed.txt', 'original\n')
        self.write('pkg/unrelated.txt', 'original\n')
        self.base = self.commit('pkg/seed.txt', 'pkg/unrelated.txt')
        self.comparison('')
        self.results('source file //scripts:BUILD\nsh_test rule //scripts:child_adoption_test',
                     path='.git/proof-targets')
        repository = '+_repo_rules+generated'
        self.write(f'.git/bazel-output/external/@{repository}.marker', 'rule-digest\nFILE:@@//pkg/seed.txt source-digest\n')
        self.write('.git/child-proof-deps', f'@@{repository}//:payload.txt\n')
        rows = 'source file //pkg:BUILD.bazel'
        for path, expected in (('pkg/seed.txt', ['//scripts:child_adoption_test']), ('pkg/unrelated.txt', [])):
            self.git('reset', '--hard', self.base)
            self.write(path, 'changed\n')
            head = self.commit(path)
            for mode in ('medium', 'larger'):
                with self.subTest(path=path, mode=mode):
                    self.assertEqual(expected, self.select(head, rows, mode=(mode,)).stdout.splitlines())

    def test_a_proof_follows_a_module_extensions_recorded_file(self):
        repository = '+data_extension+generated'
        self.write('pkg/extension seed.txt', 'original\n')
        self.base = self.commit('pkg/extension seed.txt')
        self.comparison('')
        self.results('source file //scripts:BUILD\nsh_test rule //scripts:child_adoption_test',
                     path='.git/proof-targets')
        self.write('.git/child-proof-deps', f'@@{repository}//:payload.txt\n')
        self.write('.git/repository-dump', 'BZLMOD_REPO_RULE:@@+data_extension+generated\n'
                   '  Group 1:\n    SINGLE_EXTENSION:@@//:extensions.bzl%data_extension\n')
        self.write('.git/bazel-output/MODULE.bazel.lock', json.dumps({
            'lockFileVersion': 28,
            'moduleExtensions': {'//:extensions.bzl%data_extension': {'general': {
                'recordedInputs': [r'FILE:@@//pkg/extension\sseed.txt source-digest'],
                'generatedRepoSpecs': {'generated': {}},
            }}},
        }))
        self.write('pkg/extension seed.txt', 'changed\n')
        head = self.commit('pkg/extension seed.txt')
        result = self.select(head, 'source file //pkg:BUILD.bazel', mode=('larger',))
        self.assertEqual(['//scripts:child_adoption_test'], result.stdout.splitlines())

    def test_a_bazelignore_change_selects_both_proofs(self):
        child, composed = '//scripts:child_adoption_test', '//scripts:composed_workflows_test'
        self.comparison('')
        self.results(f'source file //scripts:BUILD\nsh_test rule {child}\nsh_test rule {composed}\n',
                     path='.git/proof-targets')
        self.write('.bazelignore', 'excluded\n')
        result = self.select(self.commit('.bazelignore'), 'source file //:BUILD.bazel', mode=('larger',))
        self.assertEqual([child, composed], result.stdout.splitlines())

    def test_bazelignore_referent_selects_both_proofs(self):
        path = 'config/ignore-patterns.txt'
        self.write(path, 'initial\n')
        (self.root / '.bazelignore').symlink_to(path)
        self.base = self.commit('.bazelignore', path)
        self.comparison('')
        self.write(path, 'excluded\n')
        self.assert_larger_keeps_both_proofs(self.commit(path), 'source file //:BUILD.bazel')

    def test_only_larger_selects_proofs_for_a_workspace_bazelisk_config(self):
        child, composed = '//scripts:child_adoption_test', '//scripts:composed_workflows_test'
        self.comparison('')
        self.results(f'source file //scripts:BUILD\nsh_test rule {child}\nsh_test rule {composed}',
                     path='.git/proof-targets')
        self.write('.bazeliskrc', 'BAZELISK_HOME_LINUX=/dev/null\n')
        head = self.commit('.bazeliskrc')
        for mode, expected in (('larger', [child, composed]), ('medium', [])):
            with self.subTest(mode=mode):
                result = self.select(head, 'source file //:BUILD.bazel', mode=(mode,))
                self.assertEqual(expected, result.stdout.splitlines())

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
        comparison = self.comparison('source file //pkg/nested:BUILD\n')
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

    def test_larger_ignores_starlark_loaded_only_by_an_inactive_input(self):
        self.write('pkg/defs.bzl', 'driver_data = []\n')
        self.base = self.commit()
        self.comparison('')
        self.write('.git/unconfigured-proof-loads', '//pkg:defs.bzl\n')
        self.results('source file //scripts:BUILD\nsh_test rule //scripts:child_adoption_test\n',
                     path='.git/proof-targets')
        self.write('pkg/defs.bzl', 'driver_data = ["input"]\n')
        head = self.commit('pkg/defs.bzl')
        result = self.select(head, 'source file //pkg:BUILD.bazel\n', mode=('larger',))
        self.assertEqual([], result.stdout.splitlines())

    def test_larger_selects_a_proof_that_loses_a_globbed_input(self):
        fixture = 'pkg/nested/removed'
        proof = '//scripts:child_adoption_test'
        comparison = self.comparison('source file //pkg/nested:BUILD\n')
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
        self.comparison('source file //scripts/unrelated:BUILD.bazel\n')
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



class SharedModuleInputsTest(RequiredFixture):
    def test_shared_reads_a_declared_rc_path_with_punctuation(self):
        rc = 'pkg/local@fixtures.rc'
        self.write('.github/actions/setup-bazel/ci-rc-files', rc + '\n')
        self.write(rc, '# Original.\n')
        base = self.commit()
        self.write(rc, '# Edited.\n')
        self.assert_shared_paths(base, self.commit(rc), [rc])

    def test_shared_rc_discovery_does_not_need_build_events(self):
        rc = 'pkg/local.rc'
        self.write('.github/actions/setup-bazel/ci-rc-files', rc + '\n')
        self.write(rc, '# Original.\n')
        base = self.commit()
        self.write(rc, '# Edited.\n')
        self.assert_shared_paths(base, self.commit(rc), [rc])

    def test_shared_root_module_uses_statement_changes(self):
        module = '''module(name = "fixture")

bazel_dep(name = "rules_go", version = "0.65.0")
bazel_dep(name = "gazelle", version = "0.54.0")

zig = use_extension("@hermetic_cc_toolchain//toolchain:ext.bzl", "toolchains")
use_repo(zig, "zig_sdk")

register_toolchains("@zig_sdk//toolchain:linux_amd64")
register_toolchains("@sdk//:all")

include("//pkg/tools:tools.MODULE.bazel")

go_sdk = use_extension("@rules_go//go:extensions.bzl", "go_sdk")
go_sdk.nogo(nogo = "//:nogo")

go_deps = use_extension("@gazelle//:extensions.bzl", "go_deps")
go_deps.module(path = "example.com/a", sum = "h1:a", version = "v1.0.0")
use_repo(go_deps, "com_example_a")

releases = use_extension("//bazel:releases.bzl", "releases")
releases.release(name = "release_a", commit = "aaaa")
use_repo(releases, "release_a")

change_base = use_repo_rule("//bazel:change_base.bzl", "change_base")
change_base(name = "migrations_base", paths = ["migrations"])

sdk = use_repo_rule("//bazel:sdk.bzl", "sdk")
sdk(name = "sdk", version = "1")

runner = use_repo_rule("//bazel:runner.bzl", "runner")
runner(name = "runner", version = "1")
'''
        path = 'MODULE.bazel'
        include = 'pkg/tools/tools.MODULE.bazel'
        self.write(path, module)
        self.write(include, 'http_file = use_repo_rule("@bazel_tools//tools/build_defs/repo:http.bzl", "http_file")\n'
                   'http_file(name = "tool", url = "https://example.com/tool")\n')
        self.write('.bazelrc', 'test --run_under=@runner//:run\n')
        base = self.commit()
        cases = (
            ('comment', module.replace('module(name', '# A comment.\nmodule(name', 1), []),
            ('layout', module.replace('name = "fixture"', ' name = "fixture" '), []),
            ('go_deps_version', module.replace('"v1.0.0"', '"v1.1.0"'), [path]),
            ('go_deps_import', module.replace('use_repo(go_deps, "com_example_a")',
                                              'use_repo(go_deps, "com_example_a", "com_example_b")'), [path]),
            ('repository_rule_attribute', module.replace('["migrations"]', '["migrations", "seeds"]'), [path]),
            ('new_repository_rule_call', module + 'change_base(name = "seeds_base", paths = ["seeds"])\n', [path]),
            ('local_extension_tag', module.replace('commit = "aaaa"', 'commit = "bbbb"'), [path]),
            ('bazel_dep_version', module.replace('"0.65.0"', '"0.66.0"'), [path]),
            ('new_override', module + 'single_version_override(module_name = "rules_go", patches = ["//:go.patch"])\n', [path]),
            ('registered_toolchain', module.replace('linux_amd64', 'linux_arm64'), [path]),
            ('toolchain_order', module.replace('register_toolchains("@zig_sdk//toolchain:linux_amd64")\n'
                                                'register_toolchains("@sdk//:all")',
                                                'register_toolchains("@sdk//:all")\n'
                                                'register_toolchains("@zig_sdk//toolchain:linux_amd64")'), [path]),
            ('external_extension_tag', module.replace('"//:nogo"', '"//:other_nogo"'), [path]),
            ('external_extension_import', module.replace('go_sdk.nogo(nogo = "//:nogo")\n',
                                                          'go_sdk.nogo(nogo = "//:nogo")\n'
                                                          'use_repo(go_sdk, "go_toolchains")\n'), [path]),
            ('registered_repository', module.replace('sdk(name = "sdk", version = "1")',
                                                      'sdk(name = "sdk", version = "2")'), [path]),
            ('launcher_repository', module.replace('runner(name = "runner", version = "1")',
                                                    'runner(name = "runner", version = "2")'), [path]),
            ('extension_binding', module.replace('"//bazel:releases.bzl"', '"@other//:releases.bzl"'), [path]),
            ('nonliteral_repository_name', module + 'change_base(name = NAME, paths = ["seeds"])\n', [path]),
            ('new_statement', module + 'GO_VERSION = "1.25"\n', [path]),
            ('literal_spelling', module.replace('"fixture"', "'fixture'"), [path]),
            ('carriage_return', module.replace('\n', '\r\n', 1), [path]),
            ('invalid_module', module.replace('module(', 'module((', 1), ['//...']),
        )
        for case, text, paths in cases:
            with self.subTest(case=case):
                self.git('checkout', '-q', '--detach', base)
                self.write(path, text)
                self.assert_shared_paths(base, self.commit(path), paths)
        self.git('checkout', '-q', '--detach', base)
        self.write(include, (self.root / include).read_text().replace('/tool"', '/tool2"'))
        with self.subTest(case='included_module'):
            self.assert_shared_paths(base, self.commit(include), [include])

    def assert_shared_paths(self, base, head, paths):
        result = subprocess.run([sys.executable, '-I', SCRIPT.with_name('ci-selection-inputs.py'), 'shared', base, head],
                                cwd=self.root, env=self.env, capture_output=True, text=True)
        self.assertEqual(0, result.returncode, result.stderr)
        self.assertEqual(paths, result.stdout.splitlines(), result.stderr)
        self.assertEqual(paths == ['//...'], 'Cannot follow shared Bazel inputs:' in result.stderr, result.stderr)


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


class ProofEvidenceTest(RequiredFixture):
    child = '//scripts:child_adoption_test'
    both = [child, '//scripts:composed_workflows_test']
    repository = '+example+generated'
    marker = f'.git/bazel-output/external/@{repository}.marker'
    package = 'source file //pkg:BUILD.bazel'

    def configure_proofs(self):
        self.comparison(self.package)
        self.results('source file //scripts:BUILD\n' + '\n'.join(f'sh_test rule {proof}' for proof in self.both),
                     path='.git/proof-targets')

    def assert_selected(self, head, selected, rows=None, modes=('medium', 'larger')):
        for mode in modes:
            with self.subTest(mode=mode):
                result = self.select(head, self.package if rows is None else rows, mode=(mode,))
                self.assertEqual(selected, result.stdout.splitlines(), result.stderr)

    def test_an_unknown_root_addition_selects_every_proof(self):
        self.configure_proofs()
        path = 'unknown-workspace-input'
        self.write(path)
        self.assert_selected(self.commit(path), self.both, 'source file //:BUILD.bazel')

    def test_platform_mappings_selects_every_proof_as_a_shared_input(self):
        self.configure_proofs()
        path = 'platform_mappings'
        self.write(path)
        head = self.commit(path)
        shared = subprocess.check_output(
            [sys.executable, '-I', SCRIPT.with_name('ci-selection-inputs.py'), 'shared', self.base, head],
            cwd=self.root, env=self.env, text=True,
        )
        self.assertIn(path, shared.splitlines())
        self.assert_selected(head, self.both, 'source file //:BUILD.bazel')

    def test_a_partial_repository_dump_selects_every_proof_after_retry(self):
        self.assert_incomplete_repository_dump_selects_every_proof('BZLMOD_REPO_RULE:@@unrelated+\n')

    def test_a_repository_dump_header_without_dependencies_selects_every_proof(self):
        self.assert_incomplete_repository_dump_selects_every_proof(f'BZLMOD_REPO_RULE:@@{self.repository}\n')

    def assert_incomplete_repository_dump_selects_every_proof(self, dump):
        self.configure_proofs()
        self.write('.git/child-proof-deps', f'@@{self.repository}//:payload.txt\n')
        self.write(self.marker, 'rule-digest\n')
        self.write('pkg/seed.txt', 'changed\n')
        head = self.commit('pkg/seed.txt')
        self.write('.git/repository-dump', dump)
        self.write('.git/repository-dump-trace')
        self.assert_selected(head, self.both, modes=('larger',))
        self.assertEqual(2, len((self.root / '.git/repository-dump-trace').read_text().splitlines()))
