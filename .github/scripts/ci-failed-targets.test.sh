#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
python3 - "$script_dir/ci-failed-targets.py" <<'PY'
from concurrent.futures import ThreadPoolExecutor
import hashlib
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

writer = sys.argv.pop(1)


def event(kind, payload, label=None, **fields):
    key = {'completed': 'targetCompleted', 'finished': 'buildFinished'}.get(kind, kind)
    return {'id': {key: {'label': label} if label is not None else {}}, kind: payload, **fields}


def start(command):
    return event('started', {'command': command})


def finish(name, code):
    return event('finished', {'exitCode': {'name': name, 'code': code}}, lastMessage=True)


XML = '<testsuite><testcase name="one"/></testsuite>'
OTHER_XML = '<testsuite><testcase name="two"/></testsuite>'


def cas_uri(xml):
    data = xml.encode()
    return f'bytestream://127.0.0.1:9092/blobs/{hashlib.sha256(data).hexdigest()}/{len(data)}'


def test_attempt(label, uri, **coordinate):
    result = {'status': 'PASSED', 'testActionOutput': [{'name': 'test.xml', 'uri': uri}]}
    return event('testResult', result, id={'testResult': {'label': label, **coordinate}})


class FailedTargets(unittest.TestCase):
    def record(self, command, termination, exit_code, events=(), tail=b'', missing=False, reports=None,
               stopped_at=None, earlier=None, producer='fixture', archived=None, report_index=None, archive_links=None):
        with tempfile.TemporaryDirectory() as directory:
            bep = Path(directory) / 'bep.json'
            out = Path(directory) / 'failed-targets.json'
            index = Path(directory) / 'xml-index.json'
            for name, content in (archived or {}).items():
                file = Path(directory) / name
                file.parent.mkdir(parents=True, exist_ok=True)
                file.write_text(content)
            for name, target in (archive_links or {}).items():
                link = Path(directory) / name
                link.parent.mkdir(parents=True, exist_ok=True)
                link.symlink_to(Path(directory) / target)
            if report_index is not None:
                index.write_bytes(report_index if isinstance(report_index, bytes) else json.dumps(report_index).encode())
            if reports is not None:
                for xml in reports.values():
                    if xml is not None:
                        (Path(directory) / xml[0]).write_text(xml[1])
                index.write_text(json.dumps({uri: xml[0] for uri, xml in reports.items() if xml is not None}))
            before = Path(directory) / 'earlier.json'
            if earlier is not None:
                before.write_text(json.dumps(earlier))
            if not missing:
                bep.write_bytes(b''.join(json.dumps(e).encode() + b'\n' for e in events) + tail)
            result = subprocess.run([
                sys.executable, writer, str(bep), str(out), '--command', command,
                '--termination', termination, '--head-sha', 'a' * 40, '--base-sha', 'b' * 40,
                '--producer', producer, '--run-id', 'unit-1',
                *(['--xml-index', str(index)] if reports is not None or report_index is not None else []),
                *(['--exit-code', str(exit_code)] if exit_code is not None else []),
                *(['--stopped-at', str(stopped_at)] if stopped_at is not None else []),
                *(['--earlier', str(before)] if earlier is not None else []),
            ], capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            record = json.loads(out.read_text())
            self.assertEqual((record['version'], record['head_sha'], record['base_sha']), (1, 'a' * 40, 'b' * 40))
            self.assertEqual((record['producer'], record['run_id']), (producer, 'unit-1'))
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
            {'label': '//demo:failed', 'configuration': None, 'kind': 'test_failure', 'status': 'FAILED', 'phase': 'test'},
        ])
        self.assertEqual(record['unjudged_targets'][0]['status'], 'TOOL_HALTED_BEFORE_TESTING')

    def test_fail_fast_marker_keeps_the_attempt_and_later_aborts(self):
        for status in ('FAILED', 'TIMEOUT'):
            with self.subTest(status=status):
                uri = 'file:///runner/bazel-out/opt/testlogs/demo/failed/test.xml'
                path = 'failed-tests/demo/failed/' + hashlib.sha256(b'cfg').hexdigest() + '/test.xml'
                attempt = test_attempt('//demo:failed', uri, configuration={'id': 'cfg'})
                attempt['testResult']['status'] = status
                identity = attempt['id']['testResult']
                summary = event('testSummary', {'overallStatus': status}, id={'testSummary': identity})
                marker = event('testResult', {'status': 'FAILED_TO_BUILD', 'executionInfo': {}}, id=attempt['id'])
                aborted = {'id': {'testSummary': {'label': '//demo:unrun'}}, 'aborted': {}}
                events = [start('test'), attempt, summary, marker, finish('TESTS_FAILED', 3) | {'lastMessage': False},
                          aborted | {'lastMessage': True}]
                xml = '<testsuite><testcase name="one"><failure/></testcase></testsuite>'
                record = self.record('test', 'exited', 3, events, producer='github-actions',
                                     archived={path: xml}, report_index={uri: path})
                self.assertEqual(record['event_file'], 'complete')
                self.assertEqual(record['tests_judged'], 1)
                self.assertEqual([row['status'] for row in record['failed_targets']], [status])
                result, = record['test_attempts']
                self.assertEqual((result['status'], result['outputs']), (status, {'test.xml': uri}))
                self.assertEqual((result['case_evidence'], result['xml_path']), ('case_failure', path))
                self.assertEqual(record['unjudged_targets'], [
                    {'label': '//demo:unrun', 'configuration': None, 'status': 'ABORTED:UNKNOWN'},
                ])

    def test_duplicate_attempts_still_stop_the_reader(self):
        attempt = test_attempt('//demo:failed', 'file:///test.xml')
        attempt['testResult']['status'] = 'FAILED'
        summary = event('testSummary', {'overallStatus': 'FAILED'}, '//demo:failed')
        marker = event('testResult', {'status': 'FAILED_TO_BUILD', 'executionInfo': {}}, '//demo:failed')
        timed = event('testResult', marker['testResult'] | {'testAttemptDurationMillis': '1'}, '//demo:failed')
        for events in ([attempt, summary, attempt], [attempt, marker], [attempt, summary, timed],
                       [test_attempt('//demo:failed', 'file:///test.xml'), summary, marker],
                       [attempt, summary, marker, marker]):
            with self.subTest(events=events):
                record = self.record('test', 'exited', 3, [start('test'), *events, finish('TESTS_FAILED', 3)])
                self.assertEqual(record['event_file'], 'incomplete')

    def test_completed_build_failure_is_not_a_test_failure(self):
        failed = event('completed', {}, '//demo:broken')
        unrun = {'id': {'targetCompleted': {'label': '//demo:unrun'}}, 'aborted': {'reason': 'INCOMPLETE'}}
        record = self.record('build', 'exited', 1, [start('build'), failed, unrun, finish('BUILD_FAILURE', 1)])
        self.assertEqual(record['event_file'], 'complete')
        self.assertEqual(record['tests_judged'], 0)
        self.assertEqual(record['failed_targets'], [
            {'label': '//demo:broken', 'configuration': None, 'kind': 'build_failure', 'status': 'FAILED_TO_BUILD', 'phase': 'build'},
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

    def test_a_stopped_command_counts_the_events_before_its_stop(self):
        failed = event('testSummary', {'overallStatus': 'TIMEOUT'}, '//demo:failed')
        teardown = event('testSummary', {'overallStatus': 'FAILED'}, '//demo:teardown-artifact')
        before = [start('test'), failed]
        size = sum(len(json.dumps(e)) + 1 for e in before)
        for termination, exit_code, stopped_at, labels in (
            ('interrupted', None, size, ['//demo:failed']),
            ('timed_out', 124, size, ['//demo:failed']),
            ('interrupted', 8, size + 9, ['//demo:failed']),
            ('interrupted', None, size - 1, []),
            ('interrupted', None, None, []),
        ):
            with self.subTest(termination=termination, stopped_at=stopped_at):
                events = [*before, teardown, finish('INTERRUPTED', 8)]
                record = self.record('test', termination, exit_code, events, stopped_at=stopped_at)
                self.assertEqual([row['label'] for row in record['failed_targets']], labels)
                self.assertEqual((record['event_file'], record['events_read']), ('incomplete', stopped_at is not None))
                self.assertEqual(record['tests_judged'], len(labels) or None)

    def test_the_record_publishes_the_bound_it_read_to(self):
        # The merge bot reads the uploaded stream, which Bazel can go on writing after the snapshot
        # ci.yaml takes before its cleanup. Only this field tells the reader where that snapshot ended.
        failed = event('testSummary', {'overallStatus': 'FAILED'}, '//demo:failed')
        before = [start('test'), failed]
        size = sum(len(json.dumps(e)) + 1 for e in before)
        stopped = self.record('test', 'timed_out', 124, [*before, finish('INTERRUPTED', 8)], stopped_at=size)
        self.assertEqual(stopped['stopped_at'], size)
        exited = self.record('test', 'exited', 3, [start('test'), failed, finish('TESTS_FAILED', 3)])
        self.assertIsNone(exited['stopped_at'])

    def test_a_file_without_a_whole_first_event_was_not_read(self):
        for name, termination, exit_code, tail, stopped_at in (
            ('empty, stopped', 'interrupted', None, b'', 0),
            ('empty, exited', 'exited', 3, b'', None),
            ('first line is not JSON', 'exited', 3, b'{"id":\n', None),
        ):
            with self.subTest(name):
                record = self.record('test', termination, exit_code, tail=tail, stopped_at=stopped_at)
                self.assertEqual((record['event_file'], record['events_read'], record['failed_targets']), ('incomplete', False, []))

    def test_the_first_error_keeps_the_action_message_of_a_long_command(self):
        for command, want in (('go', 'ERROR: compile failed\ngo\nx.go:1:1: planted'), ('go ' * 5000, None)):
            with self.subTest(length=len(command)):
                printed = [f'INFO: earlier\nERROR: compile failed\n{command}\n', 'x.go:1:1: planted\nERROR: a later one\n']
                events = [start('build'), *(event('progress', {'stderr': text}) for text in printed), finish('BUILD_FAILURE', 1)]
                error = self.record('build', 'exited', 1, events)['first_error']
                self.assertEqual(error['phase'], 'build')
                self.assertTrue(error['text'].startswith('ERROR: compile failed\n'))
                self.assertTrue(error['text'].endswith('x.go:1:1: planted'))
                self.assertLess(len(error['text']), 4100)
                if want:
                    self.assertEqual(error['text'], want)

    def test_the_first_error_ends_where_bazel_goes_on(self):
        for printed, want in (
            ([('ERROR: compile failed\ntsc\n', 'x.ts(1,1): planted\n'), ('[1,016 / 1,017] Compiling y\n', ''), ('INFO: done\n', 'summary\n')],
             'ERROR: compile failed\ntsc\nx.ts(1,1): planted'),
            ([('ERROR: build interrupted\n', ''), ('ERROR: Build did NOT complete successfully\nFAILED: \n', '')], None),
            ([('ERROR: No test targets were found, yet testing was requested\n', '')], None),
        ):
            with self.subTest(want=want):
                events = [start('test'), *(event('progress', {'stderr': err, 'stdout': out}) for err, out in printed), finish('BUILD_FAILURE', 1)]
                error = self.record('test', 'exited', 1, events)['first_error']
                self.assertEqual(error and error['text'], want)

    def test_an_earlier_failure_is_added_once(self):
        row = {'configuration': None, 'kind': 'build_failure', 'status': 'FAILED_TO_BUILD', 'phase': 'test-build'}
        error = {'phase': 'test-build', 'text': 'ERROR: planted'}
        earlier = {'failed_targets': [{'label': '//demo:once', **row}, {'label': '//demo:both', **row}], 'first_error': error}
        both = event('completed', {}, '//demo:both')
        both['id']['targetCompleted']['configuration'] = {'id': 'of-the-tests'}
        record = self.record('test', 'exited', 1, [start('test'), both, finish('BUILD_FAILURE', 1)], earlier=earlier)
        self.assertEqual([(row['phase'], row['label']) for row in record['failed_targets']],
                         [('test-build', '//demo:once'), ('test', '//demo:both')])
        self.assertEqual(record['first_error'], error)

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

    def hosted_attempts(self, events, archived, index=None, *, archive_links=None):
        result = self.record('test', 'exited', 0, [start('test'), *events, finish('SUCCESS', 0)],
                             producer='github-actions', archived=archived, report_index=index, archive_links=archive_links)
        self.assertEqual(result['event_file'], 'complete')
        return [(row['label'], row['attempt'], row['case_evidence'], row['xml_path']) for row in result['test_attempts']]

    def test_an_incomplete_archive_keeps_only_attempt_bound_reports_with_verified_bytes(self):
        events = [
            test_attempt('//demo:bad', cas_uri(XML.replace('one', 'bad'))),
            test_attempt('//demo:kept', cas_uri(XML)),
            test_attempt('//demo:missing', cas_uri(OTHER_XML), attempt=2),
        ]
        archived = {
            'test-reports/demo/bad/test.xml': OTHER_XML,
            'test-reports/demo/kept/test.xml': XML,
            'test-reports/demo/missing/test.xml': OTHER_XML,
            'test-reports/demo/unrelated/run-1-shard-1-attempt-2/test.xml': OTHER_XML,
        }
        self.assertEqual(self.hosted_attempts(events, archived), [
            ('//demo:bad', 1, 'unreadable_xml', None),
            ('//demo:kept', 1, 'reported_cases', 'test-reports/demo/kept/test.xml'),
            ('//demo:missing', 2, 'missing_xml', None),
        ])

    def test_cas_evidence_can_be_shared_without_another_attempts_file_path(self):
        uri = cas_uri(XML)
        events = [test_attempt('//demo:shared', uri, attempt=number) for number in (1, 2)]
        first = 'test-reports/demo/shared/test.xml'
        second = 'test-reports/demo/shared/run-1-shard-1-attempt-2/test.xml'
        for recorded_path in (None, second):
            archived = {first: XML}
            if recorded_path:
                archived[recorded_path] = XML
            with self.subTest(recorded_path=recorded_path):
                self.assertEqual(self.hosted_attempts(events, archived, {uri: recorded_path or first}), [
                    ('//demo:shared', 1, 'reported_cases', first),
                    ('//demo:shared', 2, 'reported_cases', recorded_path),
                ])
        wrong_size = f'{uri.rsplit("/", 1)[0]}/{len(XML) + 1}'
        self.assertEqual(self.hosted_attempts([test_attempt('//demo:shared', wrong_size)], {first: XML}), [
            ('//demo:shared', 1, 'unreadable_xml', None),
        ])

    def test_a_truncated_index_does_not_hide_verified_shared_cas_evidence(self):
        uri = cas_uri(XML)
        events = [test_attempt('//demo:shared', uri, attempt=number) for number in (1, 2)]
        first = 'test-reports/demo/shared/test.xml'
        self.assertEqual(self.hosted_attempts(events, {first: XML}, b'{"'), [
            ('//demo:shared', 1, 'reported_cases', first),
            ('//demo:shared', 2, 'reported_cases', None),
        ])

    def test_archive_recovery_preserves_shard_and_configuration_paths(self):
        configs = ['one-config', 'two-config']
        uri = cas_uri(XML)
        paths = [f'failed-tests/demo/mixed/run-2-shard-3-attempt-1/{hashlib.sha256(cfg.encode()).hexdigest()}/test.xml'
                 for cfg in configs]
        events = [event('testSummary', {'overallStatus': 'FLAKY'}, '//demo:mixed')]
        events += [test_attempt('//demo:mixed', uri, configuration={'id': cfg}, run=2, shard=3) for cfg in configs]
        self.assertEqual(self.hosted_attempts(events, dict.fromkeys(paths, XML)), [
            ('//demo:mixed', 1, 'reported_cases', path) for path in paths
        ])

    def test_a_hosted_report_path_shared_by_two_attempts_is_ambiguous(self):
        uri = cas_uri(XML)
        retry = test_attempt('//demo:x', uri, attempt=2)
        nested = test_attempt('//demo:x/run-1-shard-1-attempt-2', uri)
        path = 'test-reports/demo/x/run-1-shard-1-attempt-2/test.xml'
        archive = {path: XML}
        self.assertEqual(self.hosted_attempts([retry], archive), [
            ('//demo:x', 2, 'reported_cases', path),
        ])
        self.assertEqual(self.hosted_attempts([nested], archive), [
            ('//demo:x/run-1-shard-1-attempt-2', 1, 'reported_cases', path),
        ])
        self.assertEqual(self.hosted_attempts([retry, nested], archive), [
            ('//demo:x', 2, 'missing_xml', None),
            ('//demo:x/run-1-shard-1-attempt-2', 1, 'missing_xml', None),
        ])

    def test_a_late_claimant_only_invalidates_the_shared_legacy_path(self):
        retry_label = '//demo:x'
        nested_label = '//demo:x/run-1-shard-1-attempt-2'
        uri = cas_uri(XML)
        retry = test_attempt(retry_label, uri, attempt=2)
        prefix = [start('test'), retry, event('testSummary', {'overallStatus': 'FAILED'}, retry_label)]
        cutoff = sum(len(json.dumps(row)) + 1 for row in prefix)
        path = 'failed-tests/demo/x/run-1-shard-1-attempt-2/test.xml'
        for status, wrote_xml in ((None, False), ('PASSED', True), ('FAILED', False), ('FAILED', True)):
            with self.subTest(late_summary=status, wrote_xml=wrote_xml):
                events = list(prefix)
                if status:
                    nested = test_attempt(nested_label, uri)
                    if not wrote_xml:
                        nested['testResult']['testActionOutput'] = []
                    events.extend([nested, event('testSummary', {'overallStatus': status}, nested_label)])
                record = self.record('test', 'timed_out', 124, events, stopped_at=cutoff,
                                     producer='github-actions', archived={path: XML})
                self.assertEqual(record['event_file'], 'incomplete')
                self.assertEqual([row['label'] for row in record['failed_targets']], [retry_label])
                row, = record['test_attempts']
                self.assertEqual((row['label'], row['attempt']), (retry_label, 2))
                kept = ('missing_xml', None) if status == 'FAILED' and wrote_xml else ('reported_cases', path)
                self.assertEqual((row['case_evidence'], row['xml_path']), kept)

    def test_local_source_rejection_needs_the_resolved_file_and_archive_evidence(self):
        reader = runpy.run_path(writer)
        retry_uri = cas_uri(XML)
        prefix = [start('test'), test_attempt('//demo:x', retry_uri, attempt=2),
                  event('testSummary', {'overallStatus': 'FAILED'}, '//demo:x')]
        saved = ''.join(json.dumps(row) + '\n' for row in prefix).encode()
        report = 'failed-tests/demo/x/run-1-shard-1-attempt-2/test.xml'
        with tempfile.TemporaryDirectory() as directory:
            runner = Path(directory)
            root = runner / 'bazel-bep'
            testlogs = runner / 'bazel-out/fast/testlogs'
            correct = testlogs / 'demo/x/run-1-shard-1-attempt-2/test.xml'
            wrong = testlogs / 'demo/other/test.xml'
            for path in (root / report, correct, wrong):
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(XML)
            alias = wrong.with_name('alias.xml')
            alias.symlink_to(correct)
            (runner / 'testlogs-path').write_text(f'{testlogs}\n')
            bep = root / 'bep.json'
            index = root / 'test-xml-index.json'
            for source, producer_index, expected in (
                (wrong, {retry_uri: report}, ('reported_cases', report)),
                (wrong, {}, ('missing_xml', None)),
                (wrong.with_name('unavailable.xml'), {retry_uri: report}, ('missing_xml', None)),
                (correct, {retry_uri: report, correct.as_uri(): report}, ('missing_xml', None)),
                (alias, {retry_uri: report, alias.as_uri(): report}, ('missing_xml', None)),
            ):
                with self.subTest(source=source.name, indexed=bool(producer_index)):
                    nested = test_attempt('//demo:x/run-1-shard-1-attempt-2', source.as_uri())
                    nested['testResult']['status'] = 'FAILED'
                    bep.write_bytes(saved + json.dumps(nested).encode() + b'\n')
                    index.write_text(json.dumps(producer_index))
                    evidence = reader['read_events'](bep, 'test', 124, 'a' * 40, len(saved))
                    row, = reader['test_attempts'](evidence, index, bep, len(saved))
                    self.assertEqual((row['case_evidence'], row['xml_path']), expected)

    def test_a_report_uri_the_collector_cannot_copy_does_not_claim_the_path(self):
        retry_label = '//demo:x'
        nested_label = '//demo:x/run-1-shard-1-attempt-2'
        retry_uri = cas_uri(XML)
        prefix = [start('test'), test_attempt(retry_label, retry_uri, attempt=2),
                  event('testSummary', {'overallStatus': 'FAILED'}, retry_label)]
        cutoff = sum(len(json.dumps(row)) + 1 for row in prefix)
        path = 'failed-tests/demo/x/run-1-shard-1-attempt-2/test.xml'
        for uri in ('https://example.test/report.xml', 'file://server/report.xml',
                    retry_uri.replace(':9092/', ':1234/')):
            with self.subTest(uri=uri):
                nested = test_attempt(nested_label, uri)
                nested['testResult']['status'] = 'FAILED'
                record = self.record('test', 'timed_out', 124, [*prefix, nested], stopped_at=cutoff,
                                     producer='github-actions', archived={path: XML}, report_index={retry_uri: path})
                self.assertEqual(record['exit_code'], 124)
                self.assertEqual([row['label'] for row in record['failed_targets']], [retry_label])
                row, = record['test_attempts']
                self.assertEqual((row['label'], row['case_evidence'], row['xml_path']),
                                 (retry_label, 'reported_cases', path))
                nested['testResult']['status'] = 'PASSED'
                passed_path = 'test-reports/demo/x/run-1-shard-1-attempt-2/test.xml'
                self.assertEqual(self.hosted_attempts([prefix[1], nested], {passed_path: XML}),
                                 [(retry_label, 2, 'reported_cases', passed_path),
                                  (nested_label, 1, 'missing_xml', None)])

    def test_a_late_archive_claim_survives_an_unrelated_incomplete_attempt_identity(self):
        retry_label = '//demo:x'
        nested_label = '//demo:x/run-1-shard-1-attempt-2'
        uri = cas_uri(XML)
        prefix = [start('test'), test_attempt(retry_label, uri, attempt=2),
                  event('testSummary', {'overallStatus': 'FAILED'}, retry_label)]
        cutoff = sum(len(json.dumps(row)) + 1 for row in prefix)
        path = 'failed-tests/demo/x/run-1-shard-1-attempt-2/test.xml'
        nested = test_attempt(nested_label, 'file:///out/bin/testlogs/demo/x/run-1-shard-1-attempt-2/test.xml')
        for unrelated in (test_attempt('//demo:other', uri, configuration=None), test_attempt(None, uri)):
            with self.subTest(unrelated=unrelated):
                events = [*prefix, unrelated, nested, event('testSummary', {'overallStatus': 'FAILED'}, nested_label)]
                record = self.record('test', 'timed_out', 124, events, stopped_at=cutoff,
                                     producer='github-actions', archived={path: XML}, report_index={uri: path})
                row, = record['test_attempts']
                self.assertEqual((row['label'], row['case_evidence'], row['xml_path']), (retry_label, 'missing_xml', None))
                self.assertEqual(record['exit_code'], 124)
                self.assertEqual([row['label'] for row in record['failed_targets']], [retry_label])

    def test_exited_incomplete_event_file_can_have_a_later_archive_claimant(self):
        retry_label = '//demo:x'
        nested_label = '//demo:x/run-1-shard-1-attempt-2'
        uri = cas_uri(XML)
        events = [
            start('test'), test_attempt(retry_label, uri, attempt=2),
            event('testSummary', {'overallStatus': 'FAILED'}, retry_label),
            test_attempt('//demo:other', uri, configuration=None),
            test_attempt(nested_label, uri),
            event('testSummary', {'overallStatus': 'FAILED'}, nested_label),
            finish('TESTS_FAILED', 3),
        ]
        path = 'failed-tests/demo/x/run-1-shard-1-attempt-2/test.xml'
        record = self.record('test', 'exited', 3, events, producer='github-actions',
                             archived={path: XML}, report_index={uri: path})
        row, = record['test_attempts']
        self.assertEqual((row['label'], row['case_evidence'], row['xml_path']), (retry_label, 'missing_xml', None))
        self.assertEqual(record['event_file'], 'incomplete')
        self.assertEqual([row['label'] for row in record['failed_targets']], [retry_label])

    def test_a_unique_legacy_attempt_with_null_configuration_id_keeps_its_report(self):
        label = '//demo:x'
        uri = cas_uri(XML)
        events = [start('test'), test_attempt(label, uri, configuration={'id': None})]
        cutoff = sum(len(json.dumps(row)) + 1 for row in events)
        path = 'test-reports/demo/x/test.xml'
        record = self.record('test', 'timed_out', 124, events, stopped_at=cutoff, producer='github-actions',
                             archived={path: XML}, report_index={uri: path})
        row, = record['test_attempts']
        self.assertEqual((row['label'], row['configuration'], row['case_evidence'], row['xml_path']),
                         (label, None, 'reported_cases', path))

    def test_unreadable_report_ownership_does_not_override_the_saved_verdict(self):
        reader = runpy.run_path(writer)
        retry_label = '//demo:x'
        uri = cas_uri(XML)
        prefix = [start('test'), test_attempt(retry_label, uri, attempt=2),
                  event('testSummary', {'overallStatus': 'FAILED'}, retry_label)]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            bep = root / 'bep.json'
            payload = ''.join(json.dumps(row) + '\n' for row in prefix).encode()
            bep.write_bytes(payload)
            evidence = reader['read_events'](bep, 'test', 124, 'a' * 40, len(payload))
            path = root / 'failed-tests/demo/x/run-1-shard-1-attempt-2/test.xml'
            path.parent.mkdir(parents=True)
            path.write_text(XML)
            real_open = Path.open

            def unreadable_event_file(file, *args, **kwargs):
                if file == bep:
                    raise OSError('ownership scan could not read the event file')
                return real_open(file, *args, **kwargs)

            with patch.object(Path, 'open', unreadable_event_file):
                row, = reader['test_attempts'](evidence, None, bep, len(payload))
            self.assertEqual((row['label'], row['case_evidence'], row['xml_path']), (retry_label, 'missing_xml', None))
            self.assertEqual(evidence.failures, {(retry_label, '', 'test_failure', 'FAILED')})

            real_resolve = Path.resolve
            root_resolutions = 0

            def unavailable_attachment_root(directory, *args, **kwargs):
                nonlocal root_resolutions
                if directory == root:
                    root_resolutions += 1
                    if root_resolutions == 2:
                        raise OSError('archive root became unavailable after the ownership scan')
                return real_resolve(directory, *args, **kwargs)

            with patch.object(Path, 'resolve', unavailable_attachment_root):
                row, = reader['test_attempts'](evidence, None, bep, len(payload))
            self.assertEqual(root_resolutions, 2)
            self.assertEqual((row['label'], row['case_evidence'], row['xml_path']), (retry_label, 'missing_xml', None))
            self.assertEqual(evidence.failures, {(retry_label, '', 'test_failure', 'FAILED')})

    def test_stopped_archive_keeps_retry_and_passed_neighbor_in_distinct_roots(self):
        retry_label = '//demo:x'
        nested_label = '//demo:x/run-1-shard-1-attempt-2'
        events = [start('test'), test_attempt(retry_label, cas_uri(XML), attempt=2),
                  test_attempt(nested_label, cas_uri(OTHER_XML)),
                  event('testSummary', {'overallStatus': 'FAILED'}, retry_label),
                  event('testSummary', {'overallStatus': 'PASSED'}, nested_label)]
        cutoff = sum(len(json.dumps(row)) + 1 for row in events)
        relative = 'demo/x/run-1-shard-1-attempt-2/test.xml'
        failed = 'failed-tests/' + relative
        passed = 'test-reports/' + relative
        record = self.record('test', 'timed_out', 124, events, stopped_at=cutoff, producer='github-actions',
                             archived={failed: XML, passed: OTHER_XML})
        self.assertEqual([row['label'] for row in record['failed_targets']], [retry_label])
        self.assertEqual([(row['label'], row['case_evidence'], row['xml_path']) for row in record['test_attempts']], [
            (retry_label, 'reported_cases', failed),
            (nested_label, 'reported_cases', passed),
        ])

    def test_verified_archive_file_can_rule_out_a_later_claimant(self):
        retry_label = '//demo:x'
        nested_label = '//demo:x/run-1-shard-1-attempt-2'
        retry_uri, nested_uri = cas_uri(XML), cas_uri(OTHER_XML)
        prefix = [start('test'), test_attempt(retry_label, retry_uri, attempt=2),
                  event('testSummary', {'overallStatus': 'FAILED'}, retry_label)]
        cutoff = sum(len(json.dumps(row)) + 1 for row in prefix)
        events = [*prefix, test_attempt(nested_label, nested_uri),
                  event('testSummary', {'overallStatus': 'FAILED'}, nested_label)]
        relative = 'demo/x/run-1-shard-1-attempt-2/test.xml'
        failed = 'failed-tests/' + relative
        passed = 'test-reports/' + relative
        for witness, expected in (
            (OTHER_XML, ('reported_cases', failed)),
            (OTHER_XML.replace('two', 'bad'), ('missing_xml', None)),
        ):
            with self.subTest(witness=witness):
                record = self.record('test', 'timed_out', 124, events, stopped_at=cutoff, producer='github-actions',
                                     archived={failed: XML, passed: witness},
                                     report_index={retry_uri: failed, nested_uri: passed})
                self.assertEqual([row['label'] for row in record['failed_targets']], [retry_label])
                row, = record['test_attempts']
                self.assertEqual((row['label'], row['attempt']), (retry_label, 2))
                self.assertEqual((row['case_evidence'], row['xml_path']), expected)

    def test_verified_bytes_can_narrow_collection_even_when_a_path_always_has_a_claimant(self):
        retry_label = '//demo:x'
        witness_label = '//demo:w'
        witness_uri = cas_uri(OTHER_XML)
        retry_uri = cas_uri(XML)
        prefix = [start('test'), test_attempt(retry_label, retry_uri, attempt=2),
                  event('testSummary', {'overallStatus': 'FAILED'}, retry_label),
                  test_attempt(witness_label, witness_uri, attempt=2),
                  test_attempt('//demo:other', witness_uri)]
        cutoff = sum(len(json.dumps(row)) + 1 for row in prefix)
        nested_retry = '//demo:x/run-1-shard-1-attempt-2'
        events = [*prefix, test_attempt('//demo:w/run-1-shard-1-attempt-2', retry_uri),
                  event('testSummary', {'overallStatus': 'FAILED'}, witness_label),
                  test_attempt(nested_retry, retry_uri),
                  event('testSummary', {'overallStatus': 'FAILED'}, nested_retry)]
        retry_path = 'failed-tests/demo/x/run-1-shard-1-attempt-2/test.xml'
        witness_path = 'test-reports/demo/w/run-1-shard-1-attempt-2/test.xml'
        other_path = 'test-reports/demo/other/test.xml'
        record = self.record('test', 'timed_out', 124, events, stopped_at=cutoff, producer='github-actions',
                             archived={retry_path: XML, witness_path: OTHER_XML, other_path: OTHER_XML},
                             report_index={retry_uri: retry_path, witness_uri: other_path})
        rows = {row['label']: (row['case_evidence'], row['xml_path']) for row in record['test_attempts']}
        self.assertEqual(rows, {
            '//demo:other': ('reported_cases', other_path),
            witness_label: ('reported_cases', None),
            retry_label: ('reported_cases', retry_path),
        })
        self.assertEqual([row['label'] for row in record['failed_targets']], [retry_label])

    def test_reports_remain_ambiguous_if_an_attempt_moves_after_collection(self):
        retry_label = '//demo:x'
        nested_label = '//demo:x/run-1-shard-1-attempt-2'
        uri = cas_uri(XML)
        retry = test_attempt(retry_label, uri, attempt=2)
        nested = test_attempt(nested_label, uri)
        prior = [start('test'), retry]
        path = 'test-reports/demo/x/run-1-shard-1-attempt-2/test.xml'
        for prefix, tail in (
            ([*prior, nested], [event('testSummary', {'overallStatus': 'FLAKY'}, retry_label)]),
            ([*prior, nested], [test_attempt(nested_label, uri, configuration={'id': 'new'})]),
            (prior, [nested, event('testSummary', {'overallStatus': 'FAILED'}, nested_label)]),
        ):
            with self.subTest(tail=tail):
                cutoff = sum(len(json.dumps(row)) + 1 for row in prefix)
                record = self.record('test', 'timed_out', 124, [*prefix, *tail], stopped_at=cutoff,
                                     producer='github-actions', archived={path: XML})
                self.assertEqual(record['failed_targets'], [])
                self.assertIsNone(record['tests_judged'])
                self.assertEqual(len(record['test_attempts']), len(prefix) - 1)
                self.assertEqual([(row['case_evidence'], row['xml_path']) for row in record['test_attempts']],
                                 [('missing_xml', None)] * (len(prefix) - 1))

    def test_configuration_and_failure_switches_apply_in_collector_event_order(self):
        label = '//demo:x'
        suffix = hashlib.sha256(b'first').hexdigest()
        nested = f'//demo/x:{suffix}'
        path = f'test-reports/demo/x/{suffix}/test.xml'
        uri = cas_uri(XML)
        prefix = [start('test'), test_attempt(label, uri, configuration={'id': 'first'}),
                  test_attempt(nested, uri)]
        cutoff = sum(len(json.dumps(row)) + 1 for row in prefix)
        failed = event('testSummary', {'overallStatus': 'FAILED'}, label)
        for configuration in ('first', 'second'):
            repeated = test_attempt(label, uri, configuration={'id': configuration})
            repeated['testResult']['testActionOutput'] = []
            for first, second in ((repeated, failed), (failed, repeated)):
                with self.subTest(configuration=configuration, repeated_first=first is repeated):
                    result = self.record('test', 'timed_out', 124, [*prefix, first],
                                         tail=json.dumps(second).encode(), stopped_at=cutoff,
                                         producer='github-actions', archived={path: XML}, report_index={uri: path})
                    self.assertEqual(result['failed_targets'], [])
                    self.assertIsNone(result['tests_judged'])
                    self.assertEqual(len(result['test_attempts']), 2)
                    rows = {row['label']: row for row in result['test_attempts']}
                    self.assertIsNone(rows[label]['xml_path'])
                    expected = ('missing_xml', None) if first is repeated else ('reported_cases', path)
                    self.assertEqual((rows[nested]['case_evidence'], rows[nested]['xml_path']), expected)

    def test_a_marked_archive_recovers_both_reports_without_the_uri_index(self):
        retry = test_attempt('//demo:x', cas_uri(XML), attempt=2)
        nested = test_attempt('//demo:x/run-1-shard-1-attempt-2', cas_uri(OTHER_XML))
        legacy_path = 'test-reports/demo/x/run-1-shard-1-attempt-2/test.xml'
        nested_path = (
            'test-reports/by-label/F4XWIZLNN45HQL3SOVXC2MJNONUGC4TEFUYS2YLUORSW24DUFUZA/'
            'run-1-shard-1-attempt-1/e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855/test.xml'
        )
        archive = {legacy_path: XML, nested_path: OTHER_XML, 'test-report-layout': '1\n'}
        self.assertEqual(self.hosted_attempts([retry, nested], archive), [
            ('//demo:x', 2, 'reported_cases', legacy_path),
            ('//demo:x/run-1-shard-1-attempt-2', 1, 'reported_cases', nested_path),
        ])

    def test_a_literal_by_label_package_remains_readable_in_an_older_archive(self):
        events = [test_attempt('//by-label:demo', cas_uri(XML))]
        path = 'test-reports/by-label/demo/test.xml'
        self.assertEqual(self.hosted_attempts(events, {path: XML}), [
            ('//by-label:demo', 1, 'reported_cases', path),
        ])
        self.assertEqual(self.hosted_attempts(events, {path: XML, 'test-report-layout': '1\n'}), [
            ('//by-label:demo', 1, 'missing_xml', None),
        ])

    def test_an_unknown_report_layout_keeps_the_bazel_verdict_but_refuses_case_attribution(self):
        label = '//demo:broken'
        report = test_attempt(label, cas_uri(XML))
        summary = event('testSummary', {'overallStatus': 'FAILED'}, label)
        archived = {'failed-tests/demo/broken/test.xml': XML, 'test-report-layout': '2\n'}
        record = self.record('test', 'exited', 3, [start('test'), report, summary, finish('TESTS_FAILED', 3)],
                             producer='github-actions', archived=archived)
        self.assertEqual([row['label'] for row in record['failed_targets']], [label])
        self.assertEqual([(row['case_evidence'], row['xml_path']) for row in record['test_attempts']],
                         [('unreadable_xml', None)])

    def test_a_hosted_report_at_a_symlink_is_unreadable(self):
        events = [test_attempt('//demo:linked', cas_uri(XML))]
        path = 'test-reports/demo/linked/test.xml'
        self.assertEqual(self.hosted_attempts(events, {path: XML}), [
            ('//demo:linked', 1, 'reported_cases', path),
        ])
        self.assertEqual(self.hosted_attempts(events, {'report.xml': XML}, archive_links={path: 'report.xml'}), [
            ('//demo:linked', 1, 'unreadable_xml', None),
        ])

    def test_mutable_sources_require_both_an_indexed_file_and_the_right_attempt(self):
        base = 'file:///runner/bazel-out/opt/testlogs/demo'
        first_uri = f'{base}/owned/test_attempts/attempt_1.xml'
        final_uri = f'{base}/owned/test.xml'
        wrong_uri = f'{base}/other/test.xml'
        first = 'test-reports/demo/owned/test.xml'
        second = 'test-reports/demo/owned/run-1-shard-1-attempt-2/test.xml'
        other = 'test-reports/demo/wrong-label/test.xml'
        archive = dict.fromkeys((first, second, other), XML)
        events = [test_attempt('//demo:owned', first_uri), test_attempt('//demo:owned', final_uri, attempt=2)]
        self.assertEqual(self.hosted_attempts(events, archive), [
            ('//demo:owned', 1, 'missing_xml', None),
            ('//demo:owned', 2, 'missing_xml', None),
        ])
        self.assertEqual(self.hosted_attempts([*events, test_attempt('//demo:wrong-label', wrong_uri)], archive,
                                              {first_uri: first, final_uri: second, wrong_uri: other}), [
            ('//demo:owned', 1, 'reported_cases', first),
            ('//demo:owned', 2, 'reported_cases', second),
            ('//demo:wrong-label', 1, 'missing_xml', None),
        ])
        self.assertEqual(self.hosted_attempts([events[0], test_attempt('//demo:owned', first_uri, attempt=2)],
                                              archive, {first_uri: first}), [
            ('//demo:owned', 1, 'reported_cases', first),
            ('//demo:owned', 2, 'missing_xml', None),
        ])
        self.assertEqual(self.hosted_attempts([events[0], test_attempt('//demo:owned', first_uri, attempt=2)],
                                              archive, {first_uri: second}), [
            ('//demo:owned', 1, 'missing_xml', None),
            ('//demo:owned', 2, 'missing_xml', None),
        ])

    def test_a_hosted_retry_keeps_the_indexed_first_attempt_in_both_archive_layouts(self):
        base = 'file:///runner/bazel-out/opt/testlogs/demo/retried'
        first_uri = f'{base}/test_attempts/attempt_1.xml'
        final_uri = f'{base}/test.xml'
        label = '//demo:retried'
        first = test_attempt(label, first_uri)
        first['testResult']['status'] = 'FAILED'
        retry = test_attempt(label, final_uri, attempt=2)
        summary = event('testSummary', {'overallStatus': 'FLAKY'}, label)
        old_first = 'failed-tests/demo/retried/test.xml'
        explicit_first = 'failed-tests/demo/retried/run-1-shard-1-attempt-1/test.xml'
        final = 'failed-tests/demo/retried/run-1-shard-1-attempt-2/test.xml'
        for path in (old_first, explicit_first):
            with self.subTest(path=path):
                record = self.record('test', 'exited', 0, [start('test'), first, retry, summary, finish('SUCCESS', 0)],
                                     producer='github-actions', archived={path: XML, final: OTHER_XML},
                                     report_index={first_uri: path, final_uri: final})
                self.assertEqual(record['event_file'], 'complete')
                self.assertEqual([(row['status'], row['case_evidence'], row['xml_path'])
                                  for row in record['test_attempts']], [
                    ('FAILED', 'reported_cases', path), ('PASSED', 'reported_cases', final),
                ])
        self.assertEqual(self.hosted_attempts([first, retry, summary], {explicit_first: XML, final: OTHER_XML},
                                              {first_uri: final, final_uri: explicit_first}), [
            (label, 1, 'missing_xml', None), (label, 2, 'missing_xml', None),
        ])

    def test_a_stopped_archive_can_copy_a_first_attempt_after_seeing_its_retry(self):
        label = '//demo:retried'
        uri = 'file:///runner/bazel-out/opt/testlogs/demo/retried/test_attempts/attempt_1.xml'
        first = test_attempt(label, uri)
        first['testResult']['status'] = 'FAILED'
        retry = test_attempt(label, 'file:///runner/bazel-out/opt/testlogs/demo/retried/test.xml', attempt=2)
        retry['testResult']['testActionOutput'] = []
        prefix = [start('test'), first]
        cutoff = sum(len(json.dumps(row)) + 1 for row in prefix)
        report = 'failed-tests/demo/retried/run-1-shard-1-attempt-1/test.xml'
        for tail, expected in (([], ('missing_xml', None)), ([retry], ('reported_cases', report))):
            with self.subTest(retry_seen=bool(tail)):
                record = self.record('test', 'timed_out', 124, [*prefix, *tail], stopped_at=cutoff,
                                     producer='github-actions', archived={report: XML}, report_index={uri: report})
                row, = record['test_attempts']
                self.assertEqual((row['status'], row['case_evidence'], row['xml_path']), ('FAILED', *expected))

    def test_the_explicit_first_retry_directory_can_collide_with_a_literal_target(self):
        uri = cas_uri(XML)
        label = '//demo:retried'
        nested = '//demo:retried/run-1-shard-1-attempt-1'
        first = test_attempt(label, uri)
        retry = test_attempt(label, cas_uri(OTHER_XML), attempt=2)
        path = 'test-reports/demo/retried/run-1-shard-1-attempt-1/test.xml'
        archive = {path: XML}
        self.assertEqual(self.hosted_attempts([first, retry], archive), [
            (label, 1, 'reported_cases', path), (label, 2, 'missing_xml', None),
        ])
        self.assertEqual(self.hosted_attempts([first, retry, test_attempt(nested, uri)], archive, {uri: path}), [
            (label, 1, 'missing_xml', None), (label, 2, 'missing_xml', None), (nested, 1, 'missing_xml', None),
        ])

    def test_a_mutable_final_xml_belongs_only_to_the_final_attempt(self):
        uri = 'file:///runner/bazel-out/opt/testlogs/demo/local/test.xml'
        first = 'test-reports/demo/local/test.xml'
        final = 'test-reports/demo/local/run-1-shard-1-attempt-2/test.xml'
        events = [test_attempt('//demo:local', uri), test_attempt('//demo:local', uri, attempt=2)]
        archive = {first: XML, final: OTHER_XML}
        self.assertEqual(self.hosted_attempts(events, archive, {uri: final}), [
            ('//demo:local', 1, 'missing_xml', None),
            ('//demo:local', 2, 'reported_cases', final),
        ])
        self.assertEqual(self.hosted_attempts(events, archive, {uri: first}), [
            ('//demo:local', 1, 'missing_xml', None),
            ('//demo:local', 2, 'missing_xml', None),
        ])

    def test_a_stopped_run_can_still_read_a_local_final_report_with_shard_and_run(self):
        uri = 'file:///runner/bazel-out/opt/testlogs/demo/test/shard_3_of_4_run_2_of_3/test.xml'
        path = 'test-reports/demo/test/run-2-shard-3-attempt-1/test.xml'
        events = [start('test'), test_attempt('//demo:test', uri, shard=3, run=2)]
        stopped_at = sum(len(json.dumps(row)) + 1 for row in events)
        result = self.record('test', 'interrupted', 8, events, stopped_at=stopped_at,
                             producer='github-actions', archived={path: XML}, report_index={uri: path})
        self.assertEqual(result['event_file'], 'incomplete')
        self.assertEqual([(row['case_evidence'], row['xml_path']) for row in result['test_attempts']],
                         [('reported_cases', path)])

    def test_a_stopped_archive_can_have_a_later_summary_and_configuration(self):
        uri = cas_uri(XML)
        configured = test_attempt('//demo:partial', uri, configuration={'id': 'first'})
        events = [start('test'), configured]
        stopped_at = sum(len(json.dumps(row)) + 1 for row in events)
        events += [event('testSummary', {'overallStatus': 'FAILED'}, '//demo:partial'),
                   test_attempt('//demo:partial', uri, configuration={'id': 'later'})]
        config = hashlib.sha256(b'first').hexdigest()
        path = f'failed-tests/demo/partial/{config}/test.xml'
        wrong = 'failed-tests/demo/other/test.xml'
        for index in (None, {uri: path}, {uri: wrong}):
            with self.subTest(index=index):
                result = self.record('test', 'interrupted', 8, events, stopped_at=stopped_at,
                                     producer='github-actions', archived={path: XML, wrong: XML}, report_index=index)
                self.assertEqual(result['failed_targets'], [])
                self.assertEqual([(row['configuration'], row['case_evidence'], row['xml_path'])
                                  for row in result['test_attempts']], [('first', 'reported_cases', path)])
        before_tail = 'test-reports/demo/partial/test.xml'
        result = self.record('test', 'interrupted', 8, events, stopped_at=stopped_at,
                             producer='github-actions', archived={before_tail: XML})
        self.assertEqual(result['failed_targets'], [])
        self.assertEqual([(row['configuration'], row['case_evidence'], row['xml_path'])
                          for row in result['test_attempts']], [('first', 'reported_cases', before_tail)])

    def test_a_non_string_configuration_does_not_lose_bazel_evidence(self):
        events = [start('test'), *(test_attempt('//demo:unknown', cas_uri(XML), configuration={'id': number})
                                   for number in (1, 2)), finish('SUCCESS', 0)]
        result = self.record('test', 'exited', 0, events, producer='github-actions')
        self.assertEqual(result['event_file'], 'complete')
        self.assertEqual([(row['configuration'], row['status'], row['case_evidence']) for row in result['test_attempts']],
                         [(1, 'PASSED', 'missing_xml'), (2, 'PASSED', 'missing_xml')])


@unittest.skipUnless(sys.platform == 'linux', 'uses the Linux CI timeout')
class BazelBudget(unittest.TestCase):
    PULL_REQUEST = ('test-build', 'test', 'build')
    EVENTS = {'test-build': 'test-build', 'test': 'bep', 'build': 'build'}
    RECORDS = {'test-build': 'ci-failed-targets-test-build', 'test': 'ci-failed-targets', 'build': 'ci-failed-targets-build'}

    def run_phases(self, phases, stopped, behavior, seconds=5):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            records = root / 'bazel-bep'
            bazel = root / 'bazel'
            bazel.write_text('#!/usr/bin/env bash\n'
                             '[[ $ci_bazel_phase == "$BAZEL_PROBE_STOPPED" ]] || exit 0\n'
                             'echo "Bazel locale=$LC_ALL"; echo "Bazel stderr" >&2\n'
                             'case $BAZEL_PROBE_BEHAVIOR in\n'
                             '  term) trap "exit 8" TERM; sleep infinity & wait ;;\n'
                             '  kill) trap "" TERM; exec sleep infinity ;;\n'
                             '  terminated) trap "" TERM; sleep 1; kill -TERM $PPID; exec sleep infinity ;;\n'
                             '  unrelated) echo "timeout: sending signal KILL to command" >&2; kill -KILL $$ ;;\n'
                             'esac\n')
            bazel.chmod(0o755)
            wrapper = Path(writer).with_name('ci-build-and-test.sh')
            env = dict(os.environ, PATH=f'{root}:{os.environ["PATH"]}', RUNNER_TEMP=str(root), BEP_DIR=str(records),
                       TESTED_SHA='a' * 40, BAZEL_PROBE_STOPPED=stopped, BAZEL_PROBE_BEHAVIOR=behavior, LC_ALL='POSIX',
                       CI_DISK_FLOOR_BYTES='0', CI_DISK_FLOOR_INODES_PERCENT='0')
            run = subprocess.run(['bash', '-c', 'source "$1"; ci_bazel_prepare "$2"; shift 2\n'
                                  'for phase; do ci_bazel_phase=$phase ci_bazel_run "${phase#test-}" || exit; done',
                                  'step', str(wrapper), str(seconds), *phases], env=env, text=True, capture_output=True, timeout=30)
            command = 'test' if stopped == 'test' else 'build'
            broken = event('completed', {}, '//demo:broken')
            events = [json.dumps(e) + '\n' for e in (start(command), broken, event('completed', {}, '//demo:clean-up'))]
            (records / f'{self.EVENTS[stopped]}.json').write_text(''.join(events))
            (root / f'ci-build-and-test/{self.EVENTS[stopped]}.size').write_text(str(len(''.join(events[:2]))))
            subprocess.run(['bash', str(wrapper), 'record', 'fixture', behavior], env=env, check=True)
            name = 'ci-failed-targets' if stopped == phases[0] == 'build' else self.RECORDS[stopped]
            written = {path.stem: json.loads(path.read_text()) for path in records.glob('ci-failed-targets*.json')}
            result = written.pop(name)
            self.assertLessEqual({other['termination'] for other in written.values()}, {'exited', 'not_started'})
            return run, result

    def assert_stopped(self, stopped, run, result, termination, exit_code):
        self.assertIn('Bazel locale=POSIX', run.stdout)
        self.assertIn('Bazel stderr', run.stderr)
        self.assertEqual((run.returncode, result['command'], result['termination'], result['exit_code']),
                         (exit_code, 'test' if stopped == 'test' else 'build', termination, exit_code))
        self.assertEqual([row['label'] for row in result['failed_targets']], ['//demo:broken'])

    def test_the_deadline_in_any_command_records_timeout_even_if_the_client_needs_kill(self):
        stops = [(phases, stopped, expected, *behavior)
                 for phases, stopped, expected in (
                     (('build', 'test'), 'build', 'with no tests judged'),
                     (self.PULL_REQUEST, 'test-build', 'with no tests judged'),
                     (self.PULL_REQUEST, 'test', 'while the tests ran'),
                     (self.PULL_REQUEST, 'build', 'after the tests had ended'))
                 for behavior in (('term', 124, 5), ('kill', 137, 10))]
        with ThreadPoolExecutor(len(stops)) as pool:
            runs = [pool.submit(self.run_phases, phases, stopped, behavior) for phases, stopped, _, behavior, *_ in stops]
        for (phases, stopped, expected, behavior, exit_code, minimum_elapsed), done in zip(stops, runs):
            with self.subTest(phases=phases, stopped=stopped, behavior=behavior):
                run, result = done.result()
                self.assert_stopped(stopped, run, result, 'timed_out', exit_code)
                message = re.search(r'::error::Bazel build budget expired (.+) \(budget: 5 s, elapsed: (\d+) s\)', run.stderr)
                self.assertEqual(message and message[1], expected, run.stderr)
                if message:
                    self.assertGreaterEqual(int(message[2]), minimum_elapsed)

    def test_an_unrelated_kill_keeps_interrupted_even_with_bazel_output_about_signals(self):
        for stopped in self.PULL_REQUEST:
            with self.subTest(stopped=stopped):
                run, result = self.run_phases(self.PULL_REQUEST, stopped, 'unrelated', seconds=30)
                self.assert_stopped(stopped, run, result, 'interrupted', 137)
                self.assertIn('timeout: sending signal KILL to command', run.stderr)
                self.assertNotIn('budget expired', run.stderr)

    def test_a_timeout_that_something_else_stops_keeps_interrupted_though_it_kills_the_client(self):
        run, result = self.run_phases(self.PULL_REQUEST, 'build', 'terminated', seconds=30)
        self.assert_stopped('build', run, result, 'interrupted', 137)
        self.assertIn('timeout: sending signal KILL to command', run.stderr)
        self.assertNotIn('budget expired', run.stderr)

    def test_a_command_with_no_time_left_does_not_start(self):
        run, result = self.run_phases(('build', 'test'), 'build', 'term', seconds=0)
        self.assertEqual((run.returncode, run.stdout), (124, ''))
        self.assertIn('budget expired with no tests judged (budget: 0 s', run.stderr)
        self.assertEqual((result['command'], result['termination'], result['exit_code']), (None, 'not_started', None))


unittest.main()
PY
