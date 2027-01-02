import contextlib
import io
import json
import math
import os
import re
import runpy
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import yaml

SCRIPT = Path(__file__).with_name('ci-larger-parts.py')
MODULE = runpy.run_path(str(SCRIPT))
WORKFLOWS = Path(__file__).parents[1] / 'workflows'
# The selection step runs this script of the tested checkout.
STEP_SCRIPT = Path(__file__).with_name('ci-steps') / 'select-affected-targets.sh'
TEST = '//packages/daemon/internal/daemon:daemon_test'
DAEMON = [f'{TEST}_shard_{shard}' for shard in range(1, 113)]
OTHERS = ['//packages/daemon/cmd/legion:legion_test_shard_1', '//packages/daemon/internal/daemon:daemon_kept_property_test',
          f'{TEST}_shards_test']
WARNING = f'::warning::Not judged: needs the build service: 112 shards of {TEST}.'
JUDGED = f'::notice::Judged here: 112 shards of {TEST}. Build and test signs in to the build service'
# Build and test signs in with its secret's switch and the job's OIDC request (build-service.sh).
SIGN_IN = {'LEGION_TESTED_BUILD_SERVICE': 'true', 'ACTIONS_ID_TOKEN_REQUEST_URL': 'https://token.example/request',
           'ACTIONS_ID_TOKEN_REQUEST_TOKEN': 'request-token'}


class RunnerBoundTest(unittest.TestCase):
    def test_each_shard_of_the_daemon_test_is_runner_bound(self):
        self.assertEqual({TEST}, MODULE['RUNNER_BOUND'])
        for prefix in ('', '@', '@@'):
            for label in (f'{TEST}_shard_1', f'{TEST}_shard_2', f'{TEST}_shard_112', f'{TEST}_shard_1000'):
                with self.subTest(label=prefix + label):
                    self.assertEqual(TEST, MODULE['bound_test'](prefix + label))

    def test_other_tests_of_the_package_and_lookalikes_are_not(self):
        for label in (*OTHERS, TEST, f'{TEST}_shard_', f'{TEST}_shard_0', f'{TEST}_shard_02', f'{TEST}_shard_x',
                      f'{TEST}_shard_2_data', '@external' + TEST, '@external' + TEST + '_shard_2',
                      '//packages/daemon/internal/daemon/sub:daemon_test', '//other:daemon_test_shard_2'):
            with self.subTest(label=label):
                self.assertIsNone(MODULE['bound_test'](label))

    def test_hosted_parts_deal_the_sorted_labels_at_most_14_to_a_part(self):
        self.assertEqual(14, MODULE['HOSTED_LABELS_PER_WORKER'])
        for count in (0, 1, 14, 15, 28, 29, 112, 113):
            labels = DAEMON[:count] if count <= len(DAEMON) else DAEMON + [f'{TEST}_shard_{n}' for n in range(113, count + 1)]
            with self.subTest(count=count):
                parts = MODULE['hosted_parts'](list(reversed(labels)))
                self.assertEqual(math.ceil(count / 14), len(parts))
                self.assertEqual(sorted(labels), sorted(label for part in parts for label in part))
                for index, part in enumerate(parts):
                    self.assertEqual(sorted(labels)[index::len(parts)], part)
                if parts:
                    sizes = [len(part) for part in parts]
                    self.assertLessEqual(max(sizes), 14)
                    self.assertLessEqual(max(sizes) - min(sizes), 1)
        self.assertEqual([14] * 8, [len(part) for part in MODULE['hosted_parts'](DAEMON)])


class HoldTest(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.selection = self.root / 'affected-targets.txt'
        self.held = self.root / 'bazel-bep/not-judged.txt'
        self.held.parent.mkdir()
        self.enterContext(mock.patch.dict(os.environ))
        for name in SIGN_IN:
            os.environ.pop(name, None)

    def hold(self, labels):
        self.selection.write_text(''.join(f'{label}\n' for label in labels))
        printed = io.StringIO()
        with contextlib.redirect_stdout(printed):
            MODULE['hold'](self.selection, self.held)
        return printed.getvalue()

    def test_hold_moves_each_runner_bound_shard_to_the_not_judged_list(self):
        labels = sorted(DAEMON + OTHERS)
        printed = self.hold(labels)
        self.assertEqual(''.join(f'{label}\n' for label in labels if label not in DAEMON), self.selection.read_text())
        self.assertEqual(''.join(f'{label}\n' for label in labels if label in DAEMON), self.held.read_text())
        self.assertTrue(printed.startswith(WARNING), printed)
        self.assertIn('Main cache runs them after the merge', printed)
        self.assertIn("not-judged.txt in this job's bazel-bep-larger artifact", printed)

    def test_a_selection_of_runner_bound_shards_alone_becomes_empty(self):
        self.hold([f'@@{TEST}_shard_1', f'{TEST}_shard_7'])
        self.assertEqual('', self.selection.read_text())
        self.assertEqual(f'@@{TEST}_shard_1\n{TEST}_shard_7\n', self.held.read_text())

    def test_hold_changes_nothing_without_runner_bound_shards(self):
        for labels in ([], OTHERS):
            with self.subTest(labels=labels):
                self.assertEqual('', self.hold(labels))
                self.assertEqual(''.join(f'{label}\n' for label in labels), self.selection.read_text())
                self.assertFalse(self.held.exists())

    def test_hold_keeps_the_shards_where_build_and_test_signs_in_to_the_build_service(self):
        labels = sorted(DAEMON + OTHERS)
        os.environ.update(SIGN_IN)
        printed = self.hold(labels)
        self.assertEqual(''.join(f'{label}\n' for label in labels), self.selection.read_text())
        self.assertFalse(self.held.exists())
        self.assertTrue(printed.startswith(JUDGED), printed)
        self.assertNotIn('Not judged', printed)

    def test_hold_holds_the_shards_where_build_and_test_cannot_sign_in(self):
        labels = sorted(DAEMON + OTHERS)
        for name, value in [('LEGION_TESTED_BUILD_SERVICE', 'false'), ('LEGION_TESTED_BUILD_SERVICE', None),
                            ('ACTIONS_ID_TOKEN_REQUEST_URL', None), ('ACTIONS_ID_TOKEN_REQUEST_TOKEN', '')]:
            with self.subTest(name=name, value=value):
                os.environ.update(SIGN_IN)
                if value is None:
                    os.environ.pop(name)
                else:
                    os.environ[name] = value
                self.held.unlink(missing_ok=True)
                printed = self.hold(labels)
                self.assertEqual(''.join(f'{label}\n' for label in labels if label not in DAEMON), self.selection.read_text())
                self.assertEqual(''.join(f'{label}\n' for label in labels if label in DAEMON), self.held.read_text())
                self.assertTrue(printed.startswith(WARNING), printed)

    def test_the_command_takes_hold_and_two_paths(self):
        for args in ([], ['hold', str(self.selection)], ['take', str(self.selection), str(self.held)]):
            with self.subTest(args=args):
                ran = subprocess.run(['python3', '-I', SCRIPT, *args], capture_output=True, text=True)
                self.assertEqual(1, ran.returncode)
                self.assertIn('ci-larger-parts.py hold LABELS HELD', ran.stderr)
        self.selection.write_text(f'{TEST}_shard_1\n//pkg:a_test\n')
        ran = subprocess.run(['python3', '-I', SCRIPT, 'hold', self.selection, self.held], capture_output=True, text=True)
        self.assertEqual(0, ran.returncode, ran.stderr)
        self.assertEqual('//pkg:a_test\n', self.selection.read_text())
        self.assertIn('::warning::Not judged: needs the build service: 1 shards of', ran.stdout)


# A stand-in for `bazel query` over TREE, the tests that each label of the tree expands to.
BAZEL = '''#!/usr/bin/env python3
import json, pathlib, re, sys
root, query = pathlib.Path(__file__).parent, sys.argv[-1]
with open(root / 'asked', 'a') as asked:
    asked.write(query + '\\n')
tree, names = json.loads((root / 'tree').read_text()), re.findall('"(@*//[^"]*)"', query)
if query.startswith('kind("test_suite rule"'):
    answer = [name for name in names if tree.get(name, [name]) != [name]]
else:
    answer = sorted({test for name in names for test in tree.get(name, [])})
print('\\n'.join(answer))
sys.exit(int((root / 'exit').read_text()) or (0 if all(name in tree for name in names) else 3))
'''


class ListedTest(unittest.TestCase):
    """Run `listed` on a pull request's body with a stand-in for Bazel."""

    def listed(self, body, tree=None, selection=('//pkg:a_test',), exit_code=0):
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        for name, text in (('event', json.dumps({'pull_request': {'body': body}})), ('tree', json.dumps(tree or {})), ('env', ''),
                           ('selection', ''.join(f'{label}\n' for label in selection)), ('exit', str(exit_code)), ('bazel', BAZEL)):
            (root / name).write_text(text)
        (root / 'bazel').chmod(0o755)
        env = {name: value for name, value in os.environ.items() if name not in SIGN_IN}
        ran = subprocess.run(['python3', '-I', SCRIPT, 'listed', root / 'selection'], capture_output=True, text=True,
                             env=dict(env, GITHUB_EVENT_PATH=str(root / 'event'), GITHUB_ENV=str(root / 'env'), BAZEL=str(root / 'bazel')))
        asked = (root / 'asked').read_text().splitlines() if (root / 'asked').exists() else None
        return ran, (root / 'selection').read_text().split(), (root / 'env').read_text(), asked

    def test_the_listed_tests_join_the_selection_at_every_size(self):
        body = 'Repairs.\r\n```also-test\r\n//pkg:b_test\r\n@@//pkg:a_test\r\n//pkg:go_test\r\n```\r\nMore.\r\n'
        shards = ['//pkg:go_test_shard_1', '//pkg:go_test_shard_2']
        ran, selection, env, asked = self.listed(body, {
            '//pkg:a_test': ['//pkg:a_test'], '//pkg:b_test': ['//pkg:b_test'], '//pkg:go_test': shards})
        self.assertEqual(0, ran.returncode, ran.stderr)
        self.assertEqual(['//pkg:a_test', '//pkg:b_test', *shards], selection)
        self.assertEqual('LEGION_TEST_SIZES=small,medium,large,enormous\n', env)
        self.assertEqual('let all = tests(set("//pkg:a_test" "//pkg:b_test" "//pkg:go_test")) in '
                         r'$all except attr(tags, "[\[ ]manual[,\]]", $all)', asked[0])
        self.assertNotIn('Not judged', ran.stdout)

    def test_a_listed_label_without_a_nonmanual_test_is_named_as_not_judged(self):
        ran, selection, env, _ = self.listed('```also-test\n//pkg:b_test\n//gone:c_test\n```', {'//pkg:b_test': ['//pkg:b_test']})
        self.assertEqual(0, ran.returncode, ran.stderr)
        self.assertEqual(['//pkg:a_test', '//pkg:b_test'], selection)
        self.assertIn('::warning::Not judged: 1 listed labels are no nonmanual test of this tree: //gone:c_test\n', ran.stdout)
        ran, selection, env, _ = self.listed('```also-test\n//gone:c_test\n```')
        self.assertEqual((0, ['//pkg:a_test'], ''), (ran.returncode, selection, env))

    def test_a_shard_does_not_stand_for_its_test(self):
        shard, other = '//pkg:go_test_shard_1', '//pkg:go_test_shard_2'
        body = f'```also-test\n//pkg:go_test\n{shard}\n```'
        for name, tree, unjudged in (
                ('the tree has the shard alone', {shard: [shard]}, True),
                ('each shard of the test is manual', {shard: [shard], '//pkg:go_test': []}, True),
                ('the test has another shard', {shard: [shard], '//pkg:go_test': [other]}, False)):
            with self.subTest(name):
                ran, selection, _, _ = self.listed(body, tree)
                self.assertEqual(0, ran.returncode, ran.stderr)
                self.assertIn(shard, selection)
                self.assertEqual(unjudged, 'no nonmanual test of this tree: //pkg:go_test\n' in ran.stdout, ran.stdout)

    def test_a_body_without_a_list_changes_nothing_and_asks_nothing(self):
        for body in (None, '', 'Text with //pkg:b_test.\n```\n//pkg:b_test\n```\n', '```also-test\n```'):
            with self.subTest(body=body):
                ran, selection, env, asked = self.listed(body)
                self.assertEqual((0, '', ['//pkg:a_test'], '', None), (ran.returncode, ran.stdout, selection, env, asked))

    def test_a_line_that_is_no_label_or_a_failed_query_fails_the_step(self):
        for line in ('//...', '//pkg:b_test //pkg:c_test', '//pkg:x") union //...', 'pkg:b_test', '-//pkg:b_test', '//...:all',
                     '//pkg/...:all', '//pkg/...:b_test', '//pkg/.../sub:b_test', '//pkg:all', '//:all', '//pkg:all-targets', '//pkg:*',
                     '@@//pkg:all'):
            with self.subTest(line=line):
                ran, selection, _, asked = self.listed(f'```also-test\n//pkg:b_test\n{line}\n```')
                self.assertEqual((1, ['//pkg:a_test'], None), (ran.returncode, selection, asked))
                self.assertIn(f'needs one label a line, as //package:test, and holds: {line.lstrip("@")}', ran.stderr)
        ran, selection, _, asked = self.listed('```also-test\n//pkg:all_test\n//pkg:all.b_test\n//pkg/a..b:all/x_test\n```')
        self.assertEqual((0, 1), (ran.returncode, len(asked)), ran.stderr)
        ran, selection, _, _ = self.listed('```also-test\n//pkg:b_test\n```', exit_code=7)
        self.assertEqual((1, ['//pkg:a_test']), (ran.returncode, selection))
        self.assertIn('Bazel could not read the listed tests (exit 7)', ran.stderr)


class GuideTest(unittest.TestCase):
    """Run the guide's two commands on a record with one test of each outcome."""

    def test_the_guides_commands_name_each_test_without_a_judged_pass(self):
        attempts = {'attempts_complete': True}
        tests = {'//pkg:passed_test': dict(attempts, status='PASSED'), '//pkg:no_cases_test': dict(attempts, status='PASSED'),
                 '//pkg:failed_test': dict(attempts, status='FAILED'), '//pkg:timeout_test': dict(attempts, status='TIMEOUT'),
                 '//pkg:flaky_test': dict(attempts, status='FLAKY'), '//pkg:unknown_test': dict(attempts, status='UNKNOWN'),
                 '//pkg:partial_test': {'status': 'PASSED', 'attempts_complete': False},
                 '//pkg:aborted_test': dict(attempts, status='PASSED', abort_reason='INCOMPLETE')}
        record = {'tests': tests, 'missing': ['//pkg:missing_test'],
                  'unjudged_labels': ['//pkg:failed_test', '//pkg:missing_test', '//pkg:no_cases_test']}
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        (root / 'run-record.json').write_text(json.dumps(record))
        guide = (WORKFLOWS.parents[1] / 'docs/testing/which-tests-a-ci-job-ran.md').read_text()
        section = guide.split('\n## Tests that a pull request lists\n')[1].split('\n## ')[0]
        commands = re.findall('^```sh\n(.*?)^```$', section, re.DOTALL | re.MULTILINE)
        first, second = [subprocess.run(['bash', '-c', command], cwd=root, check=True, capture_output=True, text=True).stdout.split()
                         for command in commands]
        self.assertEqual([f'//pkg:{name}_test' for name in ('aborted', 'failed', 'flaky', 'missing', 'partial', 'timeout', 'unknown')], first)
        self.assertEqual(['//pkg:no_cases_test'], second)


class SelectionStepTest(unittest.TestCase):
    """Run the selection step of ci and Main cache with a stand-in for the comparison base's ci-required.py."""

    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.tree = self.root / 'tree'
        (self.tree / '.github/scripts/ci-steps').mkdir(parents=True)
        shutil.copy(SCRIPT, self.tree / '.github/scripts')
        shutil.copy(STEP_SCRIPT, self.tree / '.github/scripts/ci-steps')
        selector = self.root / 'base/.github/scripts/ci-required.py'
        selector.parent.mkdir(parents=True)
        selector.write_text('import os\nimport sys\nsys.stdout.write(open(os.environ["LABELS"]).read())\n')

    def steps(self):
        for workflow, job in (('ci.yaml', 'ci'), ('main-cache.yaml', 'select')):
            steps = yaml.safe_load((WORKFLOWS / workflow).read_text())['jobs'][job]['steps']
            step, = [step['run'] for step in steps if step.get('id') == 'affected']
            yield workflow, step

    def run_step(self, step, labels, mode, **given):
        runner = Path(tempfile.mkdtemp(dir=self.root))
        (runner / 'bazel-bep').mkdir()
        (runner / 'labels').write_text(''.join(f'{label}\n' for label in labels))
        (runner / 'event').write_text('{"pull_request": {"body": null}}')
        inherited = {name: value for name, value in os.environ.items() if name not in SIGN_IN}
        env = dict(inherited, LABELS=str(runner / 'labels'), GITHUB_EVENT_PATH=str(runner / 'event'), GITHUB_WORKSPACE=str(self.root / 'base'),
                   RUNNER_TEMP=str(runner), GITHUB_ENV=str(runner / 'env'), BEP_DIR=str(runner / 'bazel-bep'),
                   LEGION_PACKAGE_TESTS=mode, LEGION_PACKAGE_PARTS='["web"]' if mode == 'required' else '',
                   **dict(dict(LEGION_BASE_SHA='b' * 40, TESTED_SHA='c' * 40), **given))
        ran = subprocess.run(['bash', '-c', step], cwd=self.tree, env=env, text=True, capture_output=True)
        self.assertEqual(0, ran.returncode, ran.stdout + ran.stderr)
        self.assertEqual(f'LEGION_SELECTION_COMPLETE={env["TESTED_SHA"]}\n', (runner / 'env').read_text())
        held = runner / 'bazel-bep/not-judged.txt'
        return ran.stdout, (runner / 'affected-targets.txt').read_text().split(), held.read_text().split() if held.exists() else None

    def test_full_ci_holds_the_runner_bound_shards_and_names_them(self):
        labels = sorted(DAEMON + OTHERS)
        for workflow, step in self.steps():
            with self.subTest(workflow=workflow):
                printed, selected, held = self.run_step(step, labels, 'larger')
                self.assertEqual([label for label in labels if label not in DAEMON], selected)
                self.assertEqual(sorted(DAEMON), held)
                self.assertIn(WARNING, printed)

    def test_full_ci_judges_the_runner_bound_shards_where_build_and_test_signs_in(self):
        labels = sorted(DAEMON + OTHERS)
        for workflow, step in self.steps():
            with self.subTest(workflow=workflow):
                printed, selected, held = self.run_step(step, labels, 'larger', **SIGN_IN)
                self.assertEqual(labels, selected)
                self.assertIsNone(held)
                self.assertIn(JUDGED, printed)
                self.assertNotIn('Not judged', printed)

    def test_full_ci_without_runner_bound_shards_keeps_its_selection(self):
        for workflow, step in self.steps():
            with self.subTest(workflow=workflow):
                printed, selected, held = self.run_step(step, sorted(OTHERS), 'larger')
                self.assertEqual(sorted(OTHERS), selected)
                self.assertIsNone(held)
                self.assertNotIn('Not judged', printed)

    def test_the_required_check_holds_nothing(self):
        for workflow, step in self.steps():
            with self.subTest(workflow=workflow):
                printed, selected, held = self.run_step(step, [DAEMON[0], '//pkg:a_test'], 'required')
                self.assertEqual([DAEMON[0], '//pkg:a_test'], selected)
                self.assertIsNone(held)
                self.assertNotIn('Not judged', printed)

    def test_the_affected_selection_leaves_out_the_suites_of_go_tests(self):
        for name in ('MODULE.bazel', '.bazelversion'):
            (self.tree / name).touch()
        git = ['git', '-C', str(self.tree), '-c', 'user.name=t', '-c', 'user.email=t@example.com']
        subprocess.run([*git, 'init', '--quiet'], check=True)
        subprocess.run([*git, 'add', '.'], check=True)
        subprocess.run([*git, 'commit', '--quiet', '-m', 'base'], check=True)
        commit = subprocess.run([*git, 'rev-parse', 'HEAD'], check=True, capture_output=True, text=True).stdout.strip()
        (self.root / 'base/.github/scripts/ci-selection-inputs.py').touch()
        bazel_diff = self.root / 'bin/bazel-diff'
        bazel_diff.parent.mkdir()
        bazel_diff.write_text('#!/usr/bin/env bash\nif [[ $1 == get-impacted-targets ]]; then cp "$LABELS" "${@: -1}"; '
                              'else cp "$HASHES" "${@: -1}"; fi\n')
        bazel_diff.chmod(0o755)
        labels = ['//pkg:a_test', '//pkg:a_test_shard_2', '//pkg:b_test', '//web:e2e_all']
        hashes = self.root / 'hashes.json'
        hashes.write_text(json.dumps({'hashes': dict.fromkeys([*labels, '//pkg:a_test_shard_1'], 'Rule#')}))
        for workflow, step in self.steps():
            with self.subTest(workflow=workflow):
                _, selected, _ = self.run_step(step, labels, '', LEGION_BASE_SHA=commit, TESTED_SHA=commit, BAZEL='bazel',
                                               HASHES=str(hashes), PATH=f'{bazel_diff.parent}:{os.environ["PATH"]}')
                self.assertEqual(labels[1:], selected)


if __name__ == '__main__':
    unittest.main()
