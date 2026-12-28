#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
python3 - "$script_dir/ci-failed-targets.py" <<'PY'
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

writer = sys.argv.pop(1)


def event(kind, payload, label=None, **fields):
    key = {'completed': 'targetCompleted', 'finished': 'buildFinished'}.get(kind, kind)
    return {'id': {key: {'label': label} if label is not None else {}}, kind: payload, **fields}


def start(command):
    return event('started', {'command': command})


def finish(name, code):
    return event('finished', {'exitCode': {'name': name, 'code': code}}, lastMessage=True)


class FailedTargets(unittest.TestCase):
    def record(self, command, termination, exit_code, events=(), tail=b'', missing=False, reports=None):
        with tempfile.TemporaryDirectory() as directory:
            bep = Path(directory) / 'bep.json'
            out = Path(directory) / 'failed-targets.json'
            index = Path(directory) / 'xml-index.json'
            if reports is not None:
                for xml in reports.values():
                    if xml is not None:
                        (Path(directory) / xml[0]).write_text(xml[1])
                index.write_text(json.dumps({uri: xml[0] for uri, xml in reports.items() if xml is not None}))
            if not missing:
                bep.write_bytes(b''.join(json.dumps(e).encode() + b'\n' for e in events) + tail)
            result = subprocess.run([
                sys.executable, writer, str(bep), str(out), '--command', command,
                '--termination', termination, '--head-sha', 'a' * 40, '--base-sha', 'b' * 40,
                '--producer', 'fixture', '--run-id', 'unit-1',
                *(['--xml-index', str(index)] if reports is not None else []),
                *(['--exit-code', str(exit_code)] if exit_code is not None else []),
            ], capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            record = json.loads(out.read_text())
            self.assertEqual((record['version'], record['head_sha'], record['base_sha']), (1, 'a' * 40, 'b' * 40))
            self.assertEqual((record['producer'], record['run_id']), ('fixture', 'unit-1'))
            self.assertEqual((record['command'], record['termination'], record['exit_code']), (command, termination, exit_code))
            return record

    def test_failed_test_is_not_a_build_failure_or_an_unrun_test(self):
        failed = event('testSummary', {'overallStatus': 'FAILED'}, '//demo:failed')
        passed = event('testSummary', {'overallStatus': 'PASSED'}, '//demo:passed')
        unrun = event('testSummary', {'overallStatus': 'TOOL_HALTED_BEFORE_TESTING'}, '//demo:unrun')
        metadata = event('completed', {}, id={'targetCompleted': {'label': '//demo:failed', 'aspect': 'an aspect'}})
        record = self.record('test', 'exited', 3, [start('test'), passed, failed, unrun, metadata, finish('TESTS_FAILED', 3)])
        self.assertEqual(record['event_file'], 'complete')
        self.assertEqual(record['tests_judged'], 2)
        self.assertEqual(record['failed_targets'], [
            {'label': '//demo:failed', 'configuration': None, 'kind': 'test_failure', 'status': 'FAILED'},
        ])
        self.assertEqual(record['unjudged_targets'][0]['status'], 'TOOL_HALTED_BEFORE_TESTING')

    def test_completed_build_failure_is_not_a_test_failure(self):
        failed = event('completed', {}, '//demo:broken')
        unrun = {'id': {'targetCompleted': {'label': '//demo:unrun'}}, 'aborted': {'reason': 'INCOMPLETE'}}
        record = self.record('build', 'exited', 1, [start('build'), failed, unrun, finish('BUILD_FAILURE', 1)])
        self.assertEqual(record['event_file'], 'complete')
        self.assertEqual(record['tests_judged'], 0)
        self.assertEqual(record['failed_targets'], [
            {'label': '//demo:broken', 'configuration': None, 'kind': 'build_failure', 'status': 'FAILED_TO_BUILD'},
        ])
        self.assertEqual(record['unjudged_targets'], [
            {'label': '//demo:unrun', 'configuration': None, 'status': 'ABORTED:INCOMPLETE'},
        ])

    def test_timeout_rejects_teardown_failures_even_in_parseable_tail(self):
        false_failure = event('completed', {}, '//demo:teardown-artifact')
        record = self.record('build', 'timed_out', 124, [start('build'), false_failure, finish('BUILD_FAILURE', 1)])
        self.assertEqual(record['event_file'], 'incomplete')
        self.assertEqual(record['tests_judged'], 0)
        self.assertEqual(record['failed_targets'], [])

    def test_timeout_without_a_file_is_not_a_clean_pass(self):
        record = self.record('build', 'timed_out', 124, missing=True)
        self.assertEqual(record['event_file'], 'missing')
        self.assertEqual(record['tests_judged'], 0)
        self.assertEqual(record['failed_targets'], [])

    def test_cut_event_file_is_incomplete(self):
        record = self.record('test', 'exited', 3, [start('test')], tail=b'{"id":')
        self.assertEqual(record['event_file'], 'incomplete')
        self.assertIsNone(record['tests_judged'])
        self.assertEqual(record['failed_targets'], [])

    def test_incomplete_event_file_can_still_name_a_judged_target(self):
        failed = event('testSummary', {'overallStatus': 'FAILED'}, '//demo:failed')
        record = self.record('test', 'exited', 3, [start('test'), failed], tail=b'{"id":')
        self.assertEqual(record['event_file'], 'incomplete')
        self.assertEqual(record['tests_judged'], 1)
        self.assertEqual(record['failed_targets'][0]['label'], '//demo:failed')

    def test_event_file_from_another_revision_is_not_attributed_to_this_one(self):
        failed = event('testSummary', {'overallStatus': 'FAILED'}, '//demo:failed')
        for head, state, labels in [('b' * 40, 'incomplete', []), ('a' * 40, 'complete', ['//demo:failed'])]:
            with self.subTest(head=head):
                metadata = event('buildMetadata', {'metadata': {'COMMIT_SHA': head}})
                record = self.record('test', 'exited', 3, [start('test'), metadata, failed, finish('TESTS_FAILED', 3)])
                self.assertEqual(record['event_file'], state)
                self.assertEqual([row['label'] for row in record['failed_targets']], labels)

    def test_exited_test_with_no_eligible_targets_is_distinct(self):
        record = self.record('test', 'exited', 4, [start('test'), finish('NO_TESTS_FOUND', 4)])
        self.assertEqual(record['event_file'], 'complete')
        self.assertEqual(record['tests_judged'], 0)
        self.assertEqual(record['failed_targets'], [])

    def test_flaky_bazel_summary_is_not_a_failed_target(self):
        retry = event('testSummary', {'overallStatus': 'FLAKY'}, '//demo:flaky')
        record = self.record('test', 'exited', 0, [start('test'), retry, finish('SUCCESS', 0)])
        self.assertEqual(record['tests_judged'], 1)
        self.assertEqual(record['failed_targets'], [])
        self.assertEqual(record['test_summaries'], [
            {'label': '//demo:flaky', 'configuration': None, 'status': 'FLAKY'},
        ])

    def test_a_passing_bazel_result_does_not_imply_a_first_case_pass(self):
        events = [start('test')]
        reports = {
            'file:///renamed.xml': ('saved-retry.xml', '<testsuite><testcase name="case"><flakyFailure/></testcase></testsuite>'),
            'file:///skipped.xml': ('saved-skip.xml', '<testsuite><testcase name="case"><skipped/></testcase></testsuite>'),
            'file:///broken.xml': ('saved-broken.xml', '<testsuite>'),
            'file:///missing.xml': None,
            'file:///doctype.xml': ('saved-doctype.xml', '<!DOCTYPE testsuite [<!ENTITY text "case">]><testsuite><testcase name="&text;"/></testsuite>'),
        }
        for n, uri in enumerate(reports, start=1):
            coordinate = {'label': '//demo:suite', 'configuration': {'id': 'cfg'}, 'run': 2, 'shard': n, 'attempt': 3}
            result = {'status': 'PASSED', 'testActionOutput': [{'name': 'test.xml', 'uri': uri}]}
            if n == 1:
                result['cachedLocally'] = True
            events.append(event('testResult', result, id={'testResult': coordinate}))
        events.append(finish('SUCCESS', 0))
        record = self.record('test', 'exited', 0, events, reports=reports)
        self.assertEqual(record['failed_targets'], [])
        self.assertEqual([attempt['case_evidence'] for attempt in record['test_attempts']],
                         ['framework_retry', 'all_cases_skipped', 'unreadable_xml', 'missing_xml', 'unreadable_xml'])
        attempt = record['test_attempts'][0]
        self.assertEqual([attempt[key] for key in ('configuration', 'run', 'shard', 'attempt', 'cached')],
                         ['cfg', 2, 1, 3, True])
        self.assertEqual(attempt['xml_path'], 'saved-retry.xml')
        self.assertEqual(attempt['outputs']['test.xml'], 'file:///renamed.xml')


@unittest.skipUnless(sys.platform == 'linux', 'uses the Linux CI timeout')
class BazelBudget(unittest.TestCase):
    def run_build(self, behavior, tests_exit=''):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            bazel = root / 'bazel'
            bazel.write_text('#!/usr/bin/env python3\n'
                             'import os, signal, sys\n'
                             'print("Bazel locale=" + os.environ["LC_ALL"], flush=True)\n'
                             'print("Bazel stderr", file=sys.stderr, flush=True)\n'
                             'mode = os.environ["BAZEL_PROBE_BEHAVIOR"]\n'
                             'if mode == "unrelated":\n'
                             '    print("timeout: sending signal KILL to command", file=sys.stderr, flush=True)\n'
                             '    os.kill(os.getpid(), signal.SIGKILL)\n'
                             'signal.signal(signal.SIGTERM, (lambda *_: sys.exit(8)) if mode == "term" else signal.SIG_IGN)\n'
                             'signal.pause()\n')
            bazel.chmod(0o755)
            head = 'a' * 40
            wrapper = Path(writer).with_name('ci-build-and-test.sh')
            env = dict(os.environ, PATH=f'{root}:{os.environ["PATH"]}', RUNNER_TEMP=str(root),
                       BEP_DIR=str(root / 'bazel-bep'), TESTED_SHA=head, BAZEL_PROBE_BEHAVIOR=behavior, LC_ALL='POSIX')
            run = subprocess.run(['bash', '-c', 'source "$1"; ci_bazel_prepare 2; printf %s "$2" > "$state/test.exit"; ci_bazel_run build',
                                  'test', str(wrapper), tests_exit], env=env, text=True, capture_output=True, timeout=15)
            subprocess.run(['bash', str(wrapper), 'record', 'fixture', behavior], env=env, check=True)
            record = 'ci-failed-targets-build.json' if tests_exit else 'ci-failed-targets.json'
            result = json.loads((root / 'bazel-bep' / record).read_text())
            self.assertIn('Bazel locale=POSIX', run.stdout)
            self.assertIn('Bazel stderr', run.stderr)
            return run, result

    def test_budget_expiry_records_timeout_even_if_the_client_needs_kill(self):
        for behavior, exit_code, minimum_elapsed in (('term', 124, 2), ('kill', 137, 7)):
            with self.subTest(behavior=behavior):
                run, result = self.run_build(behavior)
                self.assertEqual(run.returncode, exit_code)
                self.assertEqual((result['command'], result['termination'], result['exit_code']),
                                 ('build', 'timed_out', exit_code))
                self.assertEqual((result['tests_judged'], result['failed_targets']), (0, []))
                message = re.search(r'build budget expired with no tests judged \(budget: 2 s, elapsed: (\d+) s\)', run.stderr)
                self.assertIsNotNone(message, run.stderr)
                self.assertGreaterEqual(int(message.group(1)), minimum_elapsed)

    def test_a_build_past_its_budget_after_the_tests_says_nothing_about_them(self):
        run, result = self.run_build('term', tests_exit='0')
        self.assertEqual(run.returncode, 124)
        self.assertEqual((result['command'], result['termination'], result['exit_code']), ('build', 'timed_out', 124))
        self.assertRegex(run.stderr, r'build budget expired \(budget: 2 s, elapsed: \d+ s\)')

    def test_an_unrelated_kill_keeps_interrupted_even_with_bazel_output_about_signals(self):
        run, result = self.run_build('unrelated')
        self.assertEqual(run.returncode, 137)
        self.assertEqual((result['termination'], result['exit_code']), ('interrupted', 137))
        self.assertIn('timeout: sending signal KILL to command', run.stderr)
        self.assertNotIn('build budget expired', run.stderr)


unittest.main()
PY
