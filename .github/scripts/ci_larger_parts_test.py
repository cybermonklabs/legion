import contextlib
import hashlib
import io
import json
import math
import os
import runpy
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

import yaml

SCRIPT = Path(__file__).with_name('ci-larger-parts.py')
MODULE = runpy.run_path(str(SCRIPT))
WORKFLOWS = Path(__file__).parents[1] / 'workflows'
TEST = '//packages/daemon/internal/daemon:daemon_test'
# Shard 1 is the test itself; shard n is <test>_shard_<n>.
DAEMON = [TEST] + [f'{TEST}_shard_{shard}' for shard in range(2, 113)]
OTHERS = ['//packages/daemon/cmd/legion:legion_test', '//packages/daemon/internal/daemon:daemon_kept_property_test',
          f'{TEST}_shards_test']
WARNING = f'::warning::Not judged: needs the build service: 112 shards of {TEST}.'


class RunnerBoundTest(unittest.TestCase):
    def test_the_daemon_test_and_each_of_its_shards_are_runner_bound(self):
        self.assertEqual({TEST}, MODULE['RUNNER_BOUND'])
        for prefix in ('', '@', '@@'):
            for label in (TEST, f'{TEST}_shard_2', f'{TEST}_shard_112', f'{TEST}_shard_1000'):
                with self.subTest(label=prefix + label):
                    self.assertEqual(TEST, MODULE['bound_test'](prefix + label))

    def test_other_tests_of_the_package_and_lookalikes_are_not(self):
        for label in (*OTHERS, f'{TEST}_shard_', f'{TEST}_shard_0', f'{TEST}_shard_02', f'{TEST}_shard_x',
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
        self.hold(['@@' + TEST, f'{TEST}_shard_7'])
        self.assertEqual('', self.selection.read_text())
        self.assertEqual(f'@@{TEST}\n{TEST}_shard_7\n', self.held.read_text())

    def test_hold_changes_nothing_without_runner_bound_shards(self):
        for labels in ([], OTHERS):
            with self.subTest(labels=labels):
                self.assertEqual('', self.hold(labels))
                self.assertEqual(''.join(f'{label}\n' for label in labels), self.selection.read_text())
                self.assertFalse(self.held.exists())

    def test_the_command_takes_hold_and_two_paths(self):
        env = dict(os.environ, LEGION_BUILD_SERVICE='false')
        for args in ([], ['hold', str(self.selection)], ['take', str(self.selection), str(self.held)]):
            with self.subTest(args=args):
                ran = subprocess.run(['python3', '-I', SCRIPT, *args], env=env, capture_output=True, text=True)
                self.assertEqual(1, ran.returncode)
                self.assertIn('ci-larger-parts.py hold LABELS HELD', ran.stderr)
        self.selection.write_text(f'{TEST}\n//pkg:a_test\n')
        ran = subprocess.run(['python3', '-I', SCRIPT, 'hold', self.selection, self.held], env=env, capture_output=True, text=True)
        self.assertEqual(0, ran.returncode, ran.stderr)
        self.assertEqual('//pkg:a_test\n', self.selection.read_text())
        self.assertIn('::warning::Not judged: needs the build service: 1 shards of', ran.stdout)

    def test_the_command_holds_nothing_with_the_build_service(self):
        self.selection.write_text(f'{TEST}\n//pkg:a_test\n')
        ran = subprocess.run(['python3', '-I', SCRIPT, 'hold', self.selection, self.held],
                             env=dict(os.environ, LEGION_BUILD_SERVICE='true'), capture_output=True, text=True)
        self.assertEqual(0, ran.returncode, ran.stderr)
        self.assertEqual('', ran.stdout)
        self.assertEqual(f'{TEST}\n//pkg:a_test\n', self.selection.read_text())
        self.assertFalse(self.held.exists())


class PlannedSelectionTest(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))

    def command(self, service, *args, **env):
        ran = subprocess.run(['python3', '-I', SCRIPT, *args], capture_output=True, text=True, env=dict(
            os.environ, LEGION_BUILD_SERVICE=service, RUNNER_TEMP=str(self.root), LEGION_BASE_SHA='b' * 40,
            TESTED_SHA='a' * 40, GITHUB_RUN_ID='123', GITHUB_RUN_ATTEMPT='2', **env))
        self.assertEqual(0, ran.returncode, ran.stderr)
        return ran.stdout

    def test_the_planner_digests_the_selection_that_hold_leaves(self):
        labels = sorted(DAEMON + OTHERS)
        listed = self.root / 'larger-targets.txt'
        selected = self.root / 'affected-targets.txt'
        for service, kept in (('false', sorted(OTHERS)), ('true', labels)):
            with self.subTest(service=service):
                listed.write_text(''.join(f'{label}\n' for label in labels))
                selected.write_text(listed.read_text())
                planned = self.command(service, 'digest', listed).strip()
                self.command(service, 'hold', selected, self.root / 'not-judged.txt')
                self.assertEqual(kept, sorted(selected.read_text().splitlines()))
                self.assertEqual(hashlib.sha256(''.join(f'{label}\n' for label in kept).encode()).hexdigest(), planned)
                parts = json.loads(self.command(service, 'plan', listed) or '[]')
                if service == 'false':
                    self.assertEqual([], parts)
                    self.assertIn('planned larger tests (3)', self.command(
                        service, 'verify', LEGION_SELECTION_SHA256=planned, LEGION_PACKAGE_PARTS=''))
                    continue
                self.assertEqual(['1', '2', '3', '4'], parts)
                taken = []
                for name in parts:
                    selected.write_text(listed.read_text())
                    self.command(service, 'take', LEGION_SELECTION_SHA256=planned, LEGION_PACKAGE_PARTS=json.dumps(parts),
                                 LEGION_PACKAGE_PART=name, BEP_DIR=str(self.root / f'bep-{name}'))
                    taken += selected.read_text().splitlines()
                self.assertEqual(labels, sorted(taken))


class SelectionStepTest(unittest.TestCase):
    """Run the selection step of ci and Main cache with a stand-in for the comparison base's ci-required.py."""

    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.tree = self.root / 'tree'
        (self.tree / '.github/scripts').mkdir(parents=True)
        for script in (SCRIPT, SCRIPT.with_name('ci-package-parts.py')):
            shutil.copy(script, self.tree / '.github/scripts')
        selector = self.root / 'base/.github/scripts/ci-required.py'
        selector.parent.mkdir(parents=True)
        selector.write_text('import os\nimport sys\nsys.stdout.write(open(os.environ["LABELS"]).read())\n')

    def steps(self):
        for workflow, job in (('ci.yaml', 'ci'), ('main-cache.yaml', 'select')):
            steps = yaml.safe_load((WORKFLOWS / workflow).read_text())['jobs'][job]['steps']
            step, = [step['run'] for step in steps if step.get('id') == 'affected']
            yield workflow, step

    def run_step(self, step, labels, mode, service='false'):
        runner = Path(tempfile.mkdtemp(dir=self.root))
        (runner / 'bazel-bep').mkdir()
        (runner / 'labels').write_text(''.join(f'{label}\n' for label in labels))
        env = dict(os.environ, LABELS=str(runner / 'labels'), GITHUB_WORKSPACE=str(self.root / 'base'),
                   RUNNER_TEMP=str(runner), GITHUB_ENV=str(runner / 'env'), BEP_DIR=str(runner / 'bazel-bep'),
                   LEGION_PACKAGE_TESTS=mode, LEGION_PACKAGE_PARTS='["web"]' if mode == 'required' else '',
                   LEGION_BASE_SHA='b' * 40, TESTED_SHA='c' * 40, LEGION_BUILD_SERVICE=service)
        ran = subprocess.run(['bash', '-c', step], cwd=self.tree, env=env, text=True, capture_output=True)
        self.assertEqual(0, ran.returncode, ran.stdout + ran.stderr)
        self.assertEqual(f'LEGION_SELECTION_COMPLETE={"c" * 40}\n', (runner / 'env').read_text())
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

    def test_full_ci_without_runner_bound_shards_keeps_its_selection(self):
        for workflow, step in self.steps():
            with self.subTest(workflow=workflow):
                printed, selected, held = self.run_step(step, sorted(OTHERS), 'larger')
                self.assertEqual(sorted(OTHERS), selected)
                self.assertIsNone(held)
                self.assertNotIn('Not judged', printed)

    def test_full_ci_with_the_build_service_holds_nothing(self):
        labels = sorted(DAEMON + OTHERS)
        for workflow, step in self.steps():
            with self.subTest(workflow=workflow):
                printed, selected, held = self.run_step(step, labels, 'larger', service='true')
                self.assertEqual(labels, selected)
                self.assertIsNone(held)
                self.assertNotIn('Not judged', printed)

    def test_the_required_check_holds_nothing(self):
        migrations = ['//packages/envoy:edited_migrations', '//packages/envoy:squawk_migrations']
        for workflow, step in self.steps():
            with self.subTest(workflow=workflow):
                printed, selected, held = self.run_step(step, [TEST, '//pkg:a_test'], 'required')
                self.assertEqual(sorted([TEST, '//pkg:a_test', *migrations]), selected)
                self.assertIsNone(held)
                self.assertNotIn('Not judged', printed)


if __name__ == '__main__':
    unittest.main()
