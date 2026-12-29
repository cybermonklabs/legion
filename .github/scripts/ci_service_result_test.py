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
    'recipe_sha': '7' * 40,
}


def phase(kind, exit_code=0, **changes):
    return {
        'exit_code': exit_code,
        'selection_sha256': SELECTION,
        'command': ['bazel', 'build' if kind == 'test_build' else kind,
                    '--config=ci', '--target_pattern_file=<affected-targets>',
                    *(['--build_tag_filters=-manual'] if kind == 'build' else
                      ['--build_tests_only', '--test_tag_filters=-manual', '--test_size_filters=small'])],
        **changes,
    }


def raw_receipt(**changes):
    return dict({
        **BINDING,
        'evidence_sha256': 'd' * 64,
        'worker_record_sha256': 'e' * 64,
        'selection': {'patterns': 3, 'small_tests': 1, 'sha256': SELECTION, 'docker_tests': 1},
        'build': phase('build'),
        'test_build': phase('test_build'),
        'test': phase('test'),
        'inventory': True,
        'slow_cases': True,
        'workspace_guard': True,
        'workspace_guard_required': False,
        'runtime': {'bazel_sandbox': 'linux-sandbox', 'sandbox_options_sha256': '7' * 64,
                    'user_namespace_exit': 0, 'docker': {'start': 'passed', 'isolation': 'passed', 'stop': 'passed'}},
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

    def test_protected_receipts_require_the_reporters_exact_recipe_in_every_mode(self):
        verify_binding = reporter['verify_binding']
        for mode, extras in (
            ('pr', {}),
            ('staging', {}),
            ('main-cache', {'push_before': '4' * 40, 'select_all': False}),
            ('exact-target', {'evidence': 'go-cases', 'labels_sha256': 'b' * 64, 'request_id': 'relay-91'}),
        ):
            binding = {**BINDING, 'mode': mode, **extras}
            verify_binding(raw_receipt(**binding), binding)
            with self.subTest(mode=mode), self.assertRaisesRegex(ValueError, 'wrong recipe_sha'):
                verify_binding(raw_receipt(**{**binding, 'recipe_sha': '8' * 40}), binding)

    def test_success_requires_digest_and_the_fixed_public_command_flags(self):
        with self.assertRaisesRegex(ValueError, 'private evidence digest'):
            verify_verdict(check_run(receipt=raw_receipt(evidence_sha256=None)), BINDING)
        test = phase('test')
        test['command'].append('--execution_log_compact_file=/some/private/path')
        with self.assertRaisesRegex(ValueError, 'unexpected test flags'):
            verify_verdict(check_run(receipt=raw_receipt(test=test)), BINDING)

    def test_current_receipt_can_report_only_the_single_run_and_attempt_pair(self):
        test = phase('test')
        test['command'].extend(['--flaky_test_attempts=1', '--runs_per_test=1'])
        record = raw_receipt(test=test)
        self.assertEqual(verify_verdict(check_run(receipt=record), BINDING), record)
        for retry_flag in (None, '--runs_per_test=2'):
            with self.subTest(retry_flag=retry_flag):
                command = test['command'][:-1] + ([] if retry_flag is None else [retry_flag])
                malformed = raw_receipt(test={**test, 'command': command})
                with self.assertRaisesRegex(ValueError, 'unexpected test flags'):
                    verify_verdict(check_run(receipt=malformed), BINDING)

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

    def test_failure_artifact_distinguishes_the_reported_cause_from_an_unavailable_archive(self):
        observed = {'first_failed_phase': 'workspace_guard', 'exit_code': 3,
                    'failed_targets': ['//bazel/go:check_go_work_sum']}
        receipt = {**BINDING, 'archive_unavailable': True, 'reported_failure': observed}
        main = reporter['main']
        with tempfile.TemporaryDirectory() as root:
            out = Path(root) / 'verdict.json'
            check = check_run(receipt=receipt, conclusion='failure')
            with (patch('sys.argv', ['ci-service-result.py', 'wait', str(out)]),
                  patch.dict(main.__globals__, {
                      'github_request': lambda _: dict(BINDING), 'wait_for_receipt': lambda _: check,
                  }),
                  self.assertRaisesRegex(ValueError, 'failure')):
                main()
            record = json.loads(out.read_text())
        self.assertEqual(record['outcome'], 'non_passing_result')
        self.assertTrue(record['archive_unavailable'])
        self.assertEqual(record['reported_failure'], observed)
        self.assertFalse({'first_failed_phase', 'failed_targets', 'evidence_sha256', 'worker_record_sha256'} & record.keys())
        with self.assertRaisesRegex(ValueError, 'archive'):
            verify_verdict(check_run(receipt=raw_receipt(archive_unavailable=True, reported_failure=observed)), BINDING)

    def test_failure_artifact_keeps_the_original_exit_when_the_archive_has_no_bazel_phase(self):
        main = reporter['main']
        receipt = {**BINDING, 'reported_failure': {'exit_code': 1},
                   'evidence_sha256': 'd' * 64, 'worker_record_sha256': 'e' * 64}
        check = check_run(receipt=receipt, conclusion='failure')
        with tempfile.TemporaryDirectory() as root:
            out = Path(root) / 'verdict.json'
            with (patch('sys.argv', ['ci-service-result.py', 'wait', str(out)]),
                  patch.dict(main.__globals__, {
                      'github_request': lambda _: dict(BINDING), 'wait_for_receipt': lambda _: check,
                  }),
                  self.assertRaisesRegex(ValueError, 'failure')):
                main()
            record = json.loads(out.read_text())
        self.assertEqual(record.get('reported_failure'), {'exit_code': 1})
        self.assertEqual(record['conclusion'], 'failure')
        self.assertEqual(record['evidence_sha256'], 'd' * 64)
        self.assertEqual(record['worker_record_sha256'], 'e' * 64)
        self.assertFalse({'archive_unavailable', 'first_failed_phase'} & record.keys())

    def test_deadline_artifact_keeps_only_a_verified_phase_prefix_and_the_exact_budget(self):
        main = reporter['main']
        receipt = raw_receipt(timeout_seconds=3600, prepare_budget_seconds=3590,
                              stop_reason='build-test-deadline', workspace_guard_required=True)
        receipt.pop('build')
        receipt.pop('test')
        for name, changes, verified in (
            ('complete prerequisite and unstarted tail', {}, True),
            ('different deadline', {'timeout_seconds': 1200}, False),
            ('non-integer deadline', {'timeout_seconds': 3600.0}, False),
            ('different preparation budget', {'prepare_budget_seconds': 3600}, False),
            ('earlier failed prerequisite', {'test_build': phase('test_build', 1)}, False),
            ('gap before final build', {'build': phase('build')}, False),
            ('different phase selection', {'test_build': phase('test_build', selection_sha256='a' * 64)}, False),
            ('unverified archive', {'worker_record_sha256': None}, False),
            ('different job', {'job_id': BINDING['job_id'] + 1}, False),
        ):
            with self.subTest(name=name), tempfile.TemporaryDirectory() as root:
                out = Path(root) / 'verdict.json'
                check = check_run(receipt={**receipt, **changes}, conclusion='timed_out')
                with (patch('sys.argv', ['ci-service-result.py', 'wait', str(out)]),
                      patch.dict(main.__globals__, {
                          'github_request': lambda _: dict(BINDING), 'wait_for_receipt': lambda _: check,
                      }),
                      self.assertRaisesRegex(ValueError, 'timed_out')):
                    main()
                record = json.loads(out.read_text())
                self.assertEqual(record['conclusion'], 'failure')
                self.assertFalse({'test', 'workspace_guard_phase', 'build'} & record.keys())
                if verified:
                    self.assertEqual(record['timeout_seconds'], 3600)
                    self.assertEqual(record['prepare_budget_seconds'], 3590)
                    self.assertEqual(record['stop_reason'], 'build-test-deadline')
                    self.assertEqual(record['test_build'], phase('test_build'))
                    self.assertEqual(record['evidence_sha256'], 'd' * 64)
                    self.assertEqual(record['worker_record_sha256'], 'e' * 64)
                else:
                    self.assertFalse({'timeout_seconds', 'test_build', 'evidence_sha256'} & record.keys())
        with self.assertRaisesRegex(ValueError, 'deadline receipt'):
            verify_verdict(check_run(receipt=raw_receipt(timeout_seconds=3600)), BINDING)

    def test_failure_artifact_preserves_first_failure_and_every_verified_phase(self):
        main = reporter['main']
        guard = phase('test', 3, command=[
            'bazel', 'test', '--config=ci', '//bazel/go:check_go_work_sum',
            '--build_tests_only', '--test_tag_filters=-manual', '--test_timeout=60,300,900,4200',
        ], failed_targets=['//bazel/go:check_go_work_sum'])
        prepare = phase('test_build', 1, failed_targets=['//test:cannot_compile'])
        test = phase('test', 3, failed_targets=['//test:fails_small'])
        build = phase('build', 1, failed_targets=['//pkg:fails_build'])
        original = {'run_id': 773, 'run_attempt': 1, 'job_id': BINDING['job_id'] - 1}
        for failed, command, label, earlier in (
            ('workspace_guard', guard, '//bazel/go:check_go_work_sum', {}),
            ('test_build', prepare, '//test:cannot_compile', {'test_build': prepare, 'test': test}),
        ):
            with (self.subTest(phase=failed), tempfile.TemporaryDirectory() as root):
                out = Path(root) / 'verdict.json'
                receipt = raw_receipt(
                    first_failed_phase=failed, failed_targets=[label], workspace_guard_required=True,
                    build=build,
                    workspace_guard_phase=guard, first_error='private compiler output',
                    original_attempt=original,
                    **earlier,
                )
                check = check_run(receipt=receipt, conclusion='failure')
                with (patch('sys.argv', ['ci-service-result.py', 'wait', str(out)]),
                      patch.dict(main.__globals__, {
                          'github_request': lambda _: dict(BINDING), 'wait_for_receipt': lambda _: check,
                      }),
                      self.assertRaises(ValueError)):
                    main()
                result = json.loads(out.read_text())
                self.assertEqual(result['original_attempt'], original)
                self.assertEqual(result['run_attempt'], BINDING['run_attempt'])
                self.assertEqual(result['job_id'], BINDING['job_id'])
                self.assertEqual(result['first_failed_phase'], failed)
                self.assertEqual(result['first_failed_command'], command['command'])
                self.assertEqual(result['first_failed_exit_code'], command['exit_code'])
                self.assertEqual(result['failed_targets'], [label])
                self.assertEqual(result['evidence_sha256'], 'd' * 64)
                self.assertEqual(result['workspace_guard_phase'], guard)
                self.assertEqual(result['build'], build)
                if failed == 'test_build':
                    self.assertEqual(result['test_build'], prepare)
                    self.assertEqual(result['test'], test)
                self.assertEqual(result['worker_record_sha256'], 'e' * 64)
                self.assertNotIn('private compiler output', out.read_text())

    def test_failure_artifact_refuses_a_workspace_guard_label_when_preparation_failed_first(self):
        record = raw_receipt(
            first_failed_phase='workspace_guard', workspace_guard_required=True,
            test_build=phase('test_build', 1),
        )
        with self.assertRaisesRegex(ValueError, 'test_build'):
            reporter['failure_details'](record)
        wrong_labels = {
            **record, 'first_failed_phase': 'test_build', 'failed_targets': ['//bazel/go:check_go_work_sum'],
        }
        with self.assertRaisesRegex(ValueError, 'labels'):
            reporter['failure_details'](wrong_labels)

    def test_workspace_guard_failure_observed_before_a_stop_keeps_its_label(self):
        label = '//bazel/go:check_go_work_sum'
        guard = phase('test', 124, command=[
            'bazel', 'test', '--config=ci', label, '--build_tests_only', '--test_tag_filters=-manual',
            '--test_timeout=60,300,900,4200',
        ], failed_targets=[label], stopped_bep_bytes=54159)
        record = raw_receipt(
            first_failed_phase='workspace_guard', workspace_guard_required=True,
            workspace_guard_phase=guard, failed_targets=[label],
        )
        self.assertEqual(reporter['failure_details'](record)['failed_targets'], [label])
        guard['failed_targets'] = []
        self.assertEqual(reporter['failure_details'](record), {})
        guard['failed_targets'] = [label]
        del guard['stopped_bep_bytes']
        with self.assertRaisesRegex(ValueError, 'cutoff'):
            reporter['failure_details'](record)

    def test_required_workspace_guard_needs_its_exact_passing_command(self):
        required = raw_receipt(workspace_guard_required=True)
        with self.assertRaisesRegex(ValueError, 'workspace_guard'):
            verify_verdict(check_run(receipt=required), BINDING)
        guard = phase('test', command=[
            'bazel', 'test', '--config=ci', '//bazel/go:check_go_work_sum',
            '--build_tests_only', '--test_tag_filters=-manual', '--test_timeout=60,300,900,4200',
        ])
        with_guard = {**required, 'workspace_guard_phase': guard}
        self.assertEqual(verify_verdict(check_run(receipt=with_guard), BINDING), with_guard)
        with_guard['selection'] = {**required['selection'], 'docker_tests': 2}
        self.assertEqual(verify_verdict(check_run(receipt=with_guard), BINDING), with_guard)
        guard['command'][3] = '//bazel/go:some_other_test'
        with self.assertRaisesRegex(ValueError, 'workspace_guard'):
            verify_verdict(check_run(receipt=with_guard), BINDING)

    def test_pr_success_requires_observed_sandbox_namespaces_and_docker(self):
        runtime = raw_receipt()['runtime']
        for offered in (None, {**runtime, 'bazel_sandbox': 'processwrapper-sandbox'},
                        {**runtime, 'user_namespace_exit': 1},
                        {**runtime, 'docker': {**runtime['docker'], 'isolation': 'not_observed'}}):
            with self.subTest(runtime=offered), self.assertRaisesRegex(ValueError, 'runtime'):
                verify_verdict(check_run(receipt=raw_receipt(runtime=offered)), BINDING)
        passed = verify_verdict(check_run(receipt=raw_receipt(runtime={**runtime, 'pod_runtime_class': 'private'})), BINDING)
        self.assertEqual(passed['runtime'], runtime)

    def test_pr_docker_requirement_comes_from_complete_configured_selection(self):
        receipt = raw_receipt()
        classified = {**receipt['selection'], 'docker_tests': 0}
        linux = {key: value for key, value in receipt['runtime'].items() if key != 'docker'}
        result = verify_verdict(check_run(receipt=raw_receipt(selection=classified, runtime=linux)), BINDING)
        self.assertEqual(result['selection'], classified)
        self.assertEqual(result['runtime'], linux)
        with self.assertRaisesRegex(ValueError, 'runtime'):
            verify_verdict(check_run(receipt=raw_receipt(selection=classified, runtime=None)), BINDING)

    def test_pr_rejects_missing_or_impossible_docker_classification(self):
        selection = raw_receipt()['selection']
        for offered in ({key: value for key, value in selection.items() if key != 'docker_tests'},
                        {**selection, 'docker_tests': -1}, {**selection, 'docker_tests': 2},
                        {**selection, 'docker_tests': False}):
            with self.subTest(selection=offered), self.assertRaisesRegex(ValueError, 'Docker'):
                verify_verdict(check_run(receipt=raw_receipt(selection=offered)), BINDING)

    def test_required_ci_refuses_affected_and_substituted_test_coverage(self):
        binding = {**BINDING, 'workflow_id': 397779729, 'job': 'ci', 'started_at': '2026-12-29T09:59:57Z'}
        affected = {**raw_receipt(), **binding}
        with self.assertRaises(ValueError):
            verify_verdict(check_run(receipt=affected), binding)
        receipt = {key: value for key, value in affected.items()
                   if key not in ('build', 'test_build', 'inventory', 'slow_cases', 'workspace_guard',
                                  'workspace_guard_required')}
        receipt['selection'] = {'patterns': 1, 'small_tests': 1, 'sha256': SELECTION,
                                'docker_tests': 0, 'scope': 'required'}
        receipt['runtime'] = {key: value for key, value in receipt['runtime'].items() if key != 'docker'}
        receipt['observed_labels_sha256'] = 'e' * 64
        with self.assertRaises(ValueError):
            verify_verdict(check_run(receipt=receipt), binding)
        receipt['observed_labels_sha256'] = SELECTION
        self.assertEqual(verify_verdict(check_run(receipt=receipt), binding), receipt)
        for field, value in (('workflow_id', 472768370), ('job_id', 162407015315), ('job', 'Full selection / ci'),
                             ('started_at', '2026-12-29T09:59:58Z')):
            with self.subTest(field=field), self.assertRaises(ValueError):
                verify_verdict(check_run(receipt={**receipt, field: value}), binding)
        empty_digest = 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855'
        empty = {key: value for key, value in receipt.items() if key != 'test'}
        empty['selection'] = {'patterns': 0, 'small_tests': 0, 'sha256': empty_digest,
                              'docker_tests': 0, 'scope': 'required'}
        empty['observed_labels_sha256'] = empty_digest
        self.assertEqual(verify_verdict(check_run(receipt=empty), binding), empty)

    def test_required_deadline_cannot_certify_a_test_without_the_explicit_selection(self):
        receipt = raw_receipt(workflow_id=397779729, job='ci', timeout_seconds=3600,
                              prepare_budget_seconds=3590, stop_reason='build-test-deadline',
                              test=phase('test', 124))
        del receipt['build'], receipt['test_build']
        with self.assertRaisesRegex(ValueError, 'required'):
            reporter['deadline_details'](receipt)
        receipt['selection'].update(scope='required', patterns=1)
        self.assertEqual(reporter['deadline_details'](receipt)['test']['exit_code'], 124)
        del receipt['test'], receipt['selection']
        self.assertEqual(reporter['deadline_details'](receipt)['timeout_seconds'], 3600)

    def test_required_stopped_failure_keeps_the_original_failure_and_native_exit(self):
        binding = {**BINDING, 'workflow_id': 397779729, 'job': 'ci', 'started_at': '2026-12-29T09:59:57Z'}
        label, first, frozen = '//pkg:first', '1' * 64, '2' * 64
        receipt = raw_receipt(
            **binding, native_exit=124, first_failed_phase='test', failed_targets=[label],
            timeout_seconds=3600, prepare_budget_seconds=3590, stop_reason='build-test-deadline',
            stopped_test_failure_sha256=first, test=phase(
                'test', 143, failed_targets=[label], stopped_bep_bytes=500, stopped_bep_sha256=frozen),
        )
        del receipt['build'], receipt['test_build']
        receipt['selection'].update(scope='required', patterns=1)
        details = reporter['failure_details'](receipt)
        self.assertEqual(details['failed_targets'], [label])
        self.assertEqual(details['native_exit'], 124)
        self.assertEqual(details['first_failed_exit_code'], 143)
        self.assertEqual(details['stopped_test_failure_sha256'], first)
        self.assertEqual(details['test']['stopped_bep_sha256'], frozen)
        with self.assertRaises(ValueError):
            verify_verdict(check_run(receipt=receipt), binding)
        with self.assertRaises(ValueError):
            reporter['deadline_details'](receipt)
        for changes in ({'native_exit': 143}, {'stopped_test_failure_sha256': 'unknown'},
                        {'test': phase('test', 143, failed_targets=[label], stopped_bep_bytes=500)}):
            with self.subTest(changes=changes), self.assertRaises(ValueError):
                reporter['failure_details']({**receipt, **changes})
        unavailable = dict(binding, archive_unavailable=True, reported_failure={
            'first_failed_phase': 'test', 'exit_code': 124, 'stopped_test_failure_sha256': first,
        })
        self.assertEqual(reporter['failure_details'](unavailable)['reported_failure'], unavailable['reported_failure'])

    def test_required_interrupted_failure_keeps_the_first_test_and_separate_exits(self):
        binding = {**BINDING, 'workflow_id': 397779729, 'job': 'ci', 'started_at': '2026-12-29T09:59:57Z'}
        label, first, frozen = '//pkg:first', '1' * 64, '2' * 64
        receipt = raw_receipt(
            **binding, native_exit=143, first_failed_phase='test', failed_targets=[label],
            stopped_test_failure_sha256=first, test=phase(
                'test', 137, failed_targets=[label], stopped_bep_bytes=500, stopped_bep_sha256=frozen),
        )
        del receipt['build'], receipt['test_build']
        receipt['selection'].update(scope='required', patterns=1)
        details = reporter['failure_details'](receipt)
        self.assertEqual(details['failed_targets'], [label])
        self.assertEqual(details['native_exit'], 143)
        self.assertEqual(details['first_failed_exit_code'], 137)
        self.assertEqual(details['stopped_test_failure_sha256'], first)
        self.assertNotIn('stop_reason', details)
        with self.assertRaises(ValueError):
            reporter['deadline_details'](receipt)
        with self.assertRaises(ValueError):
            verify_verdict(check_run(receipt=receipt), binding)
        unavailable = dict(binding, native_exit=143, archive_unavailable=True, reported_failure={
            'first_failed_phase': 'test', 'exit_code': 143, 'stopped_test_failure_sha256': first,
        })
        self.assertEqual(reporter['failure_details'](unavailable)['reported_failure'], unavailable['reported_failure'])
        with self.assertRaises(ValueError):
            reporter['failure_details']({**unavailable, 'native_exit': 124})
        with self.assertRaises(ValueError):
            reporter['failure_details']({**receipt, 'stop_reason': 'build-test-deadline'})

    def test_required_preserves_the_native_module_failure_before_selection(self):
        module = {'module': 'scripts/nats-census', 'stage': 'vet', 'exit': 23}
        failure = {'first_failed_phase': 'module_vet', 'exit_code': 23, 'module_vet': module}
        receipt = {**BINDING, 'workflow_id': 397779729, 'reported_failure': failure}
        for archive in ({'archive_unavailable': True}, {'evidence_sha256': 'e' * 64, 'worker_record_sha256': 'f' * 64}):
            details = reporter['failure_details']({**receipt, **archive})
            self.assertEqual(details, {**archive, 'reported_failure': failure})
        for invalid in (
            {**receipt, 'workflow_id': 472768370},
            {**receipt, 'selection': {'scope': 'required', 'small_tests': 0}},
            {**receipt, 'test': phase('test', 3)},
            {**receipt, 'reported_failure': {**failure, 'failed_targets': ['//pkg:invented']}},
            {**receipt, 'reported_failure': {**failure, 'module_vet': {**module, 'module': '../tools'}}},
            {**receipt, 'reported_failure': {**failure, 'module_vet': {**module, 'exit': 1}}},
        ):
            with self.subTest(receipt=invalid), self.assertRaisesRegex(ValueError, 'module vet'):
                reporter['failure_details'](invalid)

    def test_required_ci_binds_the_same_start_at_full_timestamp_precision(self):
        start = '2026-12-29T09:59:57'
        binding = {**BINDING, 'workflow_id': 397779729, 'job': 'ci', 'started_at': start + '.1Z'}
        check_binding = reporter['verify_binding']
        check_binding({**binding, 'started_at': start + '.100000+00:00'}, binding)
        with self.assertRaisesRegex(ValueError, 'started_at'):
            check_binding({**binding, 'started_at': start + '.100000001Z'}, binding)

    def test_existing_staging_and_main_receipts_do_not_require_pr_only_phases(self):
        for mode in ('staging', 'main-cache'):
            with self.subTest(mode=mode):
                binding = {**BINDING, 'mode': mode, 'pull_request': 0, 'ref': 'refs/heads/main'}
                if mode == 'main-cache':
                    binding.update(push_before='4' * 40, select_all=False)
                receipt = {**raw_receipt(), **binding}
                del receipt['test_build']
                del receipt['workspace_guard_required']
                del receipt['runtime']
                del receipt['selection']['docker_tests']
                self.assertEqual(verify_verdict(check_run(receipt=receipt), binding), receipt)

    def test_protected_push_request_binds_the_workflows_comparison_and_fallback(self):
        with tempfile.TemporaryDirectory() as root:
            event_path = Path(root) / 'event.json'
            env = {
                'GITHUB_EVENT_PATH': str(event_path), 'GITHUB_EVENT_NAME': 'push',
                'GITHUB_REPOSITORY_ID': str(REPO), 'GITHUB_SHA': SOURCE,
                'GITHUB_RUN_ID': str(BINDING['run_id']), 'GITHUB_RUN_ATTEMPT': str(BINDING['run_attempt']),
            }
            before = '4' * 40
            for job, ref, base, fallback in (
                ('ci', 'refs/heads/automation/merge-bot/a/1', BASE, ''),
                ('main-cache-service', 'refs/heads/main', BASE, ''),
                ('main-cache-service', 'refs/heads/main', before, 'no previous passing run'),
            ):
                with self.subTest(job=job, fallback=fallback):
                    event_path.write_text(json.dumps({
                        'repository': {'id': REPO, 'default_branch': 'main'},
                        'ref': ref, 'after': SOURCE, 'before': before,
                    }))
                    with patch.dict('os.environ', {
                        **env, 'GITHUB_JOB': job, 'GITHUB_REF': ref, 'LEGION_BASE_SHA': base,
                        'LEGION_SELECT_ALL': fallback,
                    }, clear=True):
                        request = reporter['github_request']()
                    self.assertEqual(request['base_sha'], base)
                    binding = {**request, 'job_id': BINDING['job_id'], 'recipe_sha': BINDING['recipe_sha']}
                    if job == 'main-cache-service':
                        self.assertEqual(request['push_before'], before)
                        self.assertIs(request['select_all'], bool(fallback))
                        if fallback:
                            receipt = {**binding, 'select_all': False}
                            with self.assertRaisesRegex(ValueError, 'select_all'):
                                reporter['verify_binding'](receipt, binding)
                    with self.assertRaisesRegex(ValueError, 'base_sha'):
                        reporter['verify_binding']({**binding, 'base_sha': '5' * 40}, binding)

    def test_exact_target_request_requires_protected_provenance_of_the_tested_commit(self):
        with tempfile.TemporaryDirectory() as root:
            request_path = Path(root) / 'request.json'
            equivalent_inputs = {'tested_sha': MERGE, 'request_id': 'relay-91', 'evidence': 'go-cases'}
            label = '//somewhere:go_test'
            request_path.write_text(json.dumps({
                **equivalent_inputs, 'workflow_sha': SOURCE, 'labels': [label],
            }))
            inputs = {**equivalent_inputs, 'labels': label}
            cache_path = request_path.with_name('cache.json')
            for commit, repository_commit in ((BASE, True), (MERGE, False), (MERGE, True)):
                with self.subTest(commit=commit, repository_commit=repository_commit):
                    cache_path.write_text(json.dumps({
                        'tested_sha': commit, 'repository_commit': repository_commit, 'shared_cache': False,
                    }))
                    args = ({'source_sha': SOURCE}, inputs, request_path)
                    if commit != MERGE or not repository_commit:
                        with self.assertRaisesRegex(ValueError, 'repository provenance'):
                            reporter['exact_target_request'](*args)
                    else:
                        self.assertEqual(reporter['exact_target_request'](*args)['labels'], [label])

    def test_stacked_pr_uses_its_merge_and_a_separate_protected_recipe(self):
        source = '16d30d6a34930b8641e90920512082c5f9aba73e'
        tested = '9f096458cb5ff8b1f29e77b688d35dc7d21df236'
        recipe = '24e56009c6b9d008a196f9ae5245cb58108f8003'
        with tempfile.TemporaryDirectory() as root:
            event_path = Path(root) / 'event.json'
            repo = {'id': REPO, 'default_branch': 'main'}
            pr = {'number': 16064, 'draft': False, 'head': {'repo': repo, 'sha': source},
                  'base': {'repo': repo, 'ref': 'plugins-name-transcript-source'}}
            event_path.write_text(json.dumps({'repository': repo, 'pull_request': pr}))
            with patch.dict('os.environ', {
                'GITHUB_EVENT_PATH': str(event_path), 'GITHUB_EVENT_NAME': 'pull_request',
                'GITHUB_REPOSITORY_ID': str(REPO), 'GITHUB_SHA': tested, 'GITHUB_REF': 'refs/pull/16064/merge',
                'GITHUB_JOB': 'ci', 'GITHUB_RUN_ID': '52465150975', 'GITHUB_RUN_ATTEMPT': '1',
                'LEGION_PROTECTED_RECIPE_SHA': recipe,
            }, clear=True):
                request = reporter['github_request']()
                self.assertEqual((request['tested_sha'], request['recipe_sha']), (tested, recipe))
                self.assertEqual(request['base_ref'], 'plugins-name-transcript-source')
                pr['head']['repo'] = {'id': REPO + 1}
                event_path.write_text(json.dumps({'repository': repo, 'pull_request': pr}))
                with self.assertRaisesRegex(ValueError, 'internal'):
                    reporter['github_request']()

    def test_legacy_non_pr_failure_keeps_bounded_labels_without_phase_records(self):
        label = '//somewhere:known_failure'
        for mode in ('staging', 'main-cache', 'exact-target'):
            with self.subTest(mode=mode):
                receipt = {'mode': mode, 'failed_targets': [label]}
                self.assertEqual(reporter['failure_details'](receipt), {'failed_targets': [label]})
                with self.assertRaisesRegex(ValueError, 'labels'):
                    reporter['failure_details']({**receipt, 'failed_targets': ['ambiguous label']})
        pr_receipt = raw_receipt(failed_targets=[label])
        self.assertEqual(reporter['failure_details'](pr_receipt), {})

    def test_mixed_staging_failure_cannot_publish_unverified_labels(self):
        label = '//somewhere:known_failure'
        receipt = {
            'mode': 'staging',
            'selection': {'sha256': SELECTION},
            'build': phase('build', 143, failed_targets=[label]),
            'failed_targets': [label],
        }
        self.assertEqual(reporter['failure_details'](receipt), {})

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
        for field in ('run_id', 'run_attempt'):
            with self.subTest(zero_coordinate=field), self.assertRaisesRegex(ValueError, 'active ci job'):
                verified_job([{**job, field: 0}], {**request, field: 0})

    def test_stale_workflow_recipe_fails_before_any_receipt_poll(self):
        for mode, job_name, file, workflow_sha in (
            ('pr', 'ci', 'ci.yaml', MERGE),
            ('staging', 'ci', 'ci.yaml', SOURCE),
            ('main-cache', 'main-cache-service', 'main-cache.yaml', SOURCE),
            ('exact-target', 'exact-target-service', 'test-target.yaml', SOURCE),
        ):
            for changed in (True, False):
                with self.subTest(mode=mode, changed=changed):
                    self.check_workflow_pin(job_name, mode, file, workflow_sha, changed)

    def test_optional_reusable_workflow_cannot_reach_the_required_receipt(self):
        self.check_workflow_pin('ci', 'pr', 'ci.yaml', MERGE, False, optional=True)

    def check_workflow_pin(self, job_name, mode, file, workflow_sha, changed, *, optional=False):
        wait = reporter['wait_for_receipt']
        started = datetime.now(timezone.utc) - timedelta(seconds=10)
        job_fields = {'id': BINDING['job_id'], 'run_id': BINDING['run_id'],
                      'run_attempt': BINDING['run_attempt'], 'head_sha': SOURCE, 'status': 'in_progress',
                      'started_at': started.isoformat()}
        commit = {'sha': MERGE, 'parents': [{'sha': BASE}, {'sha': SOURCE}]}
        repo = 'repos/example/legion'
        workflow = f'{repo}/contents/.github/workflows/{file}'
        receipt = check_run(external_id=f'legion-ci:773:2:{mode}', completed_at=(started + timedelta(seconds=1)).isoformat())
        job = {**job_fields, 'name': job_name}
        responses = {
            f'{repo}/actions/runs/773/attempts/2': {
                'id': 773, 'run_attempt': 2, 'event': 'pull_request', 'status': 'in_progress',
                'path': '.github/workflows/ci-full.yaml' if optional else '.github/workflows/ci.yaml',
                'workflow_id': 472768370 if optional else 397779729,
                'head_sha': SOURCE, 'repository': {'id': REPO}, 'head_repository': {'id': REPO},
                'referenced_workflows': ([{'path': 'example/legion/.github/workflows/ci.yaml',
                                          'sha': MERGE}] if optional else []),
            },
            f'{repo}/actions/runs/773/attempts/2/jobs?per_page=100': {'total_count': 1, 'jobs': [job]},
            f'{repo}/git/commits/{MERGE}': commit,
            f'{workflow}?ref={BINDING["recipe_sha"]}': {'type': 'file', 'sha': '1' * 40},
            f'{workflow}?ref={workflow_sha}': {'type': 'file', 'sha': ('2' if changed else '1') * 40},
        }

        def fetch(path, *_args, **_options):
            self.assertFalse(optional and path != f'{repo}/actions/runs/773/attempts/2',
                             'looked past the optional workflow identity')
            if '/check-runs?' in path:
                self.assertFalse(changed, 'queried receipts while the workflow differed from the pin')
                return {'total_count': 1, 'check_runs': [receipt]}, None
            return responses[path], None

        with (patch.dict(wait.__globals__, fetch=fetch),
              patch.dict('os.environ', {'GITHUB_REPOSITORY': 'example/legion',
                                        'LEGION_PROTECTED_RECIPE_SHA': BINDING['recipe_sha'],
                                        'LEGION_BUILD_SERVICE_APP_ID': str(APP)})):
            binding = {**BINDING, 'job': job_name, 'mode': mode}
            if mode != 'pr':
                del binding['recipe_sha']
            if mode in ('staging', 'main-cache'):
                binding['tested_sha'] = SOURCE
            if optional:
                with self.assertRaisesRegex(ValueError, 'canonical required CI'):
                    wait(binding)
            elif changed:
                with self.assertRaisesRegex(ValueError, 'workflow differs from the protected CI recipe'):
                    wait(binding)
            else:
                self.assertEqual(wait(binding), receipt)
                self.assertEqual(binding['recipe_sha'], BINDING['recipe_sha'])

    def test_no_eligible_tests_requires_an_empty_completed_small_test_selection(self):
        no_test = phase('test', 4)
        with self.assertRaisesRegex(ValueError, 'test'):
            verify_verdict(check_run(receipt=raw_receipt(test=no_test)), BINDING)
        runtime = raw_receipt()['runtime']
        del runtime['docker']
        empty = raw_receipt(test=no_test, runtime=runtime,
                            selection={'patterns': 3, 'small_tests': 0, 'sha256': SELECTION, 'docker_tests': 0})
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
