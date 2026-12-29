import json
import runpy
import tempfile
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path
from unittest.mock import patch


reporter = runpy.run_path(str(Path(__file__).with_name('ci-service-result.py')))
verify_parents = reporter['verify_parents']
select_receipt = reporter['select_receipt']
verify_verdict = reporter['verify_verdict']
verified_job = reporter['verified_job']

REPO = 1146927990
APP = 5341305
ATTEMPT = 'legion-ci:773:2:pr'
SOURCE = 'a' * 40
MERGE = 'b' * 40
BASE = 'c' * 40
SELECTION = 'f' * 64
BINDING = {
    'repository_id': REPO, 'run_id': 773, 'run_attempt': 2,
    'job_id': 162265753518, 'pull_request': 15188, 'base_ref': 'main',
    'source_sha': SOURCE, 'tested_sha': MERGE, 'base_sha': BASE,
    'mode': 'pr', 'ref': 'refs/pull/15188/merge',
}


def phase(kind, exit_code=0, **changes):
    return {
        'exit_code': exit_code,
        'selection_sha256': SELECTION,
        'command': ['bazel', kind, '--config=ci', '--target_pattern_file=<affected-targets>',
                    *(['--build_tag_filters=-manual'] if kind == 'build' else
                      ['--build_tests_only', '--test_tag_filters=-manual', '--test_size_filters=small'])],
        **changes,
    }


def raw_receipt(**changes):
    return dict({
        **BINDING,
        'evidence_sha256': 'd' * 64,
        'worker_record_sha256': 'e' * 64,
        'selection': {'patterns': 3, 'small_tests': 1, 'sha256': SELECTION},
        'build': phase('build'),
        'test': phase('test'),
        'inventory': True,
        'slow_cases': True,
        'workspace_guard': True,
    }, **changes)


def check_run(*, receipt=None, **changes):
    return dict({
        'id': 812,
        'name': 'legion-build-service',
        'app': {'id': APP},
        'head_sha': SOURCE,
        'external_id': ATTEMPT,
        'status': 'completed',
        'conclusion': 'success',
        'output': {'text': json.dumps(raw_receipt() if receipt is None else receipt)},
    }, **changes)


class ReceiptTests(unittest.TestCase):
    def test_merge_first_parent_is_the_comparison_base(self):
        commit = {'sha': MERGE, 'parents': [{'sha': BASE}, {'sha': SOURCE}]}
        self.assertEqual(verify_parents(commit, MERGE, SOURCE), BASE)
        with self.assertRaises(ValueError):
            verify_parents(commit, MERGE, 'd' * 40)

    def test_only_one_receipt_of_the_expected_publisher_revision_and_attempt_counts(self):
        current = check_run()
        wrong = [
            check_run(app={'id': APP + 1}),
            check_run(head_sha=MERGE),
            check_run(external_id='legion-ci:773:1:pr'),
            check_run(external_id='legion-ci:773:2:staging'),
            check_run(name='ci'),
        ]
        self.assertIsNone(select_receipt(wrong, APP, SOURCE, ATTEMPT))
        self.assertEqual(select_receipt(wrong + [current], APP, SOURCE, ATTEMPT), current)
        with self.assertRaisesRegex(ValueError, 'multiple'):
            select_receipt([current, check_run(id=813)], APP, SOURCE, ATTEMPT)

    def test_a_selected_failure_cannot_be_turned_into_success(self):
        with self.assertRaisesRegex(ValueError, 'failure'):
            verify_verdict(check_run(conclusion='failure'), BINDING)
        with self.assertRaisesRegex(ValueError, 'test'):
            verify_verdict(check_run(receipt=raw_receipt(test=phase('test', 3))), BINDING)
        with self.assertRaisesRegex(ValueError, 'failed targets'):
            verify_verdict(check_run(receipt=raw_receipt(failed_targets=['//somewhere:regression'])), BINDING)

    def test_cancelled_and_incomplete_results_cannot_pass(self):
        self.assertIsNone(verify_verdict(check_run(status='in_progress', conclusion=None), BINDING))
        with self.assertRaisesRegex(ValueError, 'cancelled'):
            verify_verdict(check_run(conclusion='cancelled'), BINDING)
        with self.assertRaisesRegex(ValueError, 'inventory'):
            verify_verdict(check_run(receipt=raw_receipt(inventory=False)), BINDING)
        with self.assertRaisesRegex(ValueError, 'build'):
            verify_verdict(check_run(receipt=raw_receipt(build=None)), BINDING)
        with self.assertRaisesRegex(ValueError, 'workspace_guard'):
            verify_verdict(check_run(receipt=raw_receipt(workspace_guard=False)), BINDING)

    def test_success_requires_both_phase_commands_to_consume_the_same_selection(self):
        no_patterns = phase('build', command=['bazel', 'build', '--config=ci', '//somewhere:else'])
        with self.assertRaisesRegex(ValueError, 'selection'):
            verify_verdict(check_run(receipt=raw_receipt(build=no_patterns)), BINDING)
        wrong_digest = phase('test', selection_sha256='e' * 64)
        with self.assertRaisesRegex(ValueError, 'selection'):
            verify_verdict(check_run(receipt=raw_receipt(test=wrong_digest)), BINDING)

    def test_success_requires_the_exact_workflow_job_attempt_and_revision(self):
        wrong = {'repository_id': REPO + 1, 'tested_sha': SOURCE, 'base_sha': 'e' * 40,
                 'source_sha': MERGE, 'run_id': 774, 'run_attempt': 1,
                 'job_id': 162265753519, 'pull_request': 15189, 'base_ref': 'other'}
        for field, value in wrong.items():
            with self.subTest(field=field), self.assertRaisesRegex(ValueError, field):
                verify_verdict(check_run(receipt=raw_receipt(**{field: value})), BINDING)
        self.assertEqual(verify_verdict(check_run(), BINDING), raw_receipt())

    def test_success_requires_digest_and_the_fixed_public_command_flags(self):
        with self.assertRaisesRegex(ValueError, 'private evidence digest'):
            verify_verdict(check_run(receipt=raw_receipt(evidence_sha256=None)), BINDING)
        test = phase('test')
        test['command'].append('--execution_log_compact_file=/some/private/path')
        with self.assertRaisesRegex(ValueError, 'unexpected test flags'):
            verify_verdict(check_run(receipt=raw_receipt(test=test)), BINDING)

    def test_reporter_publishes_a_failure_when_it_rejects_an_app_success(self):
        main = reporter['main']
        with tempfile.TemporaryDirectory() as root:
            out = Path(root) / 'verdict.json'
            check = check_run(receipt=raw_receipt(evidence_sha256=None))
            with (patch('sys.argv', ['ci-service-result.py', 'wait', str(out)]),
                  patch.dict(main.__globals__, {
                      'github_request': lambda _: dict(BINDING), 'wait_for_receipt': lambda _: check,
                  }),
                  self.assertRaisesRegex(ValueError, 'private evidence digest')):
                main()
            record = json.loads(out.read_text())
            self.assertEqual(record['outcome'], 'non_passing_result')
            self.assertEqual(record['conclusion'], 'failure')

    def test_actions_jobs_identify_one_current_job(self):
        request = {**BINDING, 'job': 'ci'}
        job = {'name': 'ci', 'id': BINDING['job_id'], 'run_id': request['run_id'],
               'run_attempt': request['run_attempt'], 'head_sha': SOURCE, 'status': 'in_progress'}
        wrong = [{**job, 'run_attempt': 1}, {**job, 'head_sha': 'e' * 40}, {**job, 'status': 'completed'}]
        with self.assertRaisesRegex(ValueError, 'active ci job'):
            verified_job(wrong, request)
        with self.assertRaisesRegex(ValueError, 'active ci job'):
            verified_job([job, {**job, 'id': job['id'] + 1}], request)
        self.assertEqual(verified_job([job, *wrong], request), job)
        merge_job = {**job, 'head_sha': MERGE}
        self.assertEqual(verified_job([merge_job], request), merge_job)

    def test_no_eligible_tests_requires_an_empty_completed_small_test_selection(self):
        no_test = phase('test', 4)
        with self.assertRaisesRegex(ValueError, 'test'):
            verify_verdict(check_run(receipt=raw_receipt(test=no_test)), BINDING)
        empty = raw_receipt(test=no_test, selection={'patterns': 3, 'small_tests': 0, 'sha256': SELECTION})
        self.assertEqual(verify_verdict(check_run(receipt=empty), BINDING), empty)

    def test_reporter_reserves_artifact_time_from_the_original_job_start(self):
        cutoff_for = reporter['reporter_cutoff']
        receipt_in_time = reporter['receipt_completed_in_time']
        start = datetime(2026, 12, 28, 10, 0, tzinfo=timezone.utc)
        job = {'started_at': start.isoformat()}
        now = start + timedelta(minutes=68)
        started, cutoff = cutoff_for(job, 'pr', now)
        self.assertEqual((started, cutoff), (start, start + timedelta(minutes=97)))
        for stamp in (start - timedelta(seconds=1), cutoff, cutoff + timedelta(seconds=1)):
            with self.subTest(stamp=stamp), self.assertRaisesRegex(ValueError, 'outside'):
                receipt_in_time({'completed_at': stamp.isoformat()}, started, cutoff)
        receipt_in_time({'completed_at': now.isoformat()}, started, cutoff)
        with self.assertRaisesRegex(ValueError, 'reporting deadline'):
            cutoff_for(job, 'pr', cutoff)
        _, exact_cutoff = cutoff_for(job, 'exact-target', start)
        self.assertEqual(exact_cutoff, start + timedelta(minutes=42))

    def test_exact_target_receipt_must_bind_labels_and_report_verified_case_evidence(self):
        binding = {**BINDING, 'mode': 'exact-target', 'ref': 'refs/heads/main', 'pull_request': 0,
                   'evidence': 'go-cases', 'labels_sha256': 'b' * 64, 'request_id': 'relay-91'}
        exact = {**binding, 'evidence_sha256': 'd' * 64, 'worker_record_sha256': 'e' * 64,
                 'exact_targets_verified': True}
        for changes, reason in (({'labels_sha256': 'c' * 64}, 'labels_sha256'),
                                ({'exact_targets_verified': False}, 'exact-target test coverage'),
                                ({'worker_record_sha256': ''}, 'supervisor record digest')):
            with self.subTest(changes=changes), self.assertRaisesRegex(ValueError, reason):
                verify_verdict(check_run(receipt={**exact, **changes}), binding)
        self.assertEqual(verify_verdict(check_run(receipt=exact), binding), exact)
