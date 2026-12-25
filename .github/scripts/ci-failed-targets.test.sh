#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
python3 - "$script_dir/ci-failed-targets.py" <<'PY'
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import yaml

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

    def test_query_failure_writes_a_pre_build_report(self):
        workspace = Path(writer).absolute().parents[2]
        for job in ('ci', 'main-cache'):
            workflow = yaml.safe_load((workspace / f'.github/workflows/{job}.yaml').read_text())
            steps = {step.get('name'): step for step in workflow['jobs'][job]['steps']}
            for status, termination in ((7, 'not_started'), (124, 'timed_out')):
                with self.subTest(job=job, status=status), tempfile.TemporaryDirectory() as directory:
                    temp = Path(directory)
                    bazel = temp / 'bazel'
                    bazel.write_text(
                        '#!/bin/sh\n'
                        'printf "%s\\n" "$1" >> "$RUNNER_TEMP/bazel-commands"\n'
                        '[ "$1" = query ] || exit 99\n'
                        f'exit {status}\n'
                    )
                    bazel.chmod(0o755)
                    (temp / 'affected-targets.txt').write_text('//demo:missing\n')
                    env = dict(os.environ, RUNNER_TEMP=directory, BEP_DIR=str(temp / 'bazel-bep'),
                               PATH=f'{directory}:{os.environ["PATH"]}', BAZEL=str(bazel),
                               GITHUB_WORKSPACE=str(workspace), GITHUB_REPOSITORY='fixture/demo',
                               GITHUB_RUN_ID='1', GITHUB_RUN_ATTEMPT='1', GITHUB_JOB=job,
                               LEGION_BASE_SHA='b' * 40, LEGION_BASE_KIND='pull-request',
                               REGISTRY_MODE='pull-request', REGISTRY_BASE_SHA='b' * 40,
                               REGISTRY_HEAD_SHA='a' * 40, TESTED_SHA='a' * 40,
                               LEGION_SELECTION_COMPLETE='a' * 40)
                    build = subprocess.run(['bash', '-c', steps['Build and test']['run']], cwd=workspace,
                                           env=env, capture_output=True, text=True)
                    self.assertEqual(build.returncode, status, build.stderr)
                    self.assertEqual((temp / 'bazel-commands').read_text(), 'query\n')
                    record = subprocess.run(
                        ['bash', '-c', steps['Record failed targets and how Bazel ended']['run']],
                        cwd=workspace, env=env, capture_output=True, text=True)
                    self.assertEqual(record.returncode, 0, record.stderr)
                    report = json.loads((temp / 'bazel-bep/ci-failed-targets.json').read_text())
                    self.assertIsNone(report['command'])
                    self.assertEqual(report['termination'], termination)
                    self.assertEqual(report['exit_code'], status)
                    self.assertEqual(report['event_file'], 'missing')
                    self.assertEqual(report['tests_judged'], 0)
                    self.assertEqual(report['failed_targets'], [])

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


unittest.main()
PY
