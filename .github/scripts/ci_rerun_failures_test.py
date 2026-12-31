import importlib.util
import io
import json
import tempfile
import unittest
import urllib.error
from pathlib import Path

SCRIPT = Path(__file__).absolute().with_name('ci-rerun-failures.py')
SPEC = importlib.util.spec_from_file_location('ci_rerun_failures', SCRIPT)
rerun = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(rerun)

REPOSITORY = 'cybermonklabs/legion'
RUN = 52869281632


def record(attempt, job='ci', failed=(), passed=()):
    """A ci-failed-targets record as ci-failed-targets.py writes it."""
    summaries = [dict(label=label, configuration='c', status=status) for label, status in failed]
    summaries += [dict(label=label, configuration='c', status='PASSED') for label in passed]
    rows = [dict(label=label, configuration='c', kind='test_failure', status=status, phase='test') for label, status in failed]
    return {
        'version': 1, 'producer': 'github-actions', 'run_id': f'{REPOSITORY}/{RUN}/{attempt}/{job}',
        'command': 'test', 'termination': 'exited', 'event_file': 'complete',
        'test_summaries': summaries, 'failed_targets': rows,
    }


def marked(*records, before=''):
    """A job log as GitHub serves it: test output, then what `mark` printed for the records."""
    with tempfile.TemporaryDirectory() as work:
        for index, content in enumerate(records):
            (Path(work) / f'ci-failed-targets{"" if index == 0 else "-build"}.json').write_text(json.dumps(content))
        out = io.StringIO()
        record_id = records[0]['run_id'] if records else f'{REPOSITORY}/{RUN}/1/ci'
        assert rerun.main(['mark', '--record-id', record_id, '--records', work], out=out) == 0
    lines = [*before.splitlines(), *out.getvalue().splitlines()]
    return ''.join(f'\ufeff2026-12-31T00:26:07.{index:07d}Z {line}\n' for index, line in enumerate(lines))


def job(job_id, attempt, name='ci', tests='failure'):
    steps = [dict(name='Set up job', conclusion='success')]
    if tests is not None:
        steps.append(dict(name='Build and test', conclusion=tests))
    return dict(id=job_id, name=name, run_attempt=attempt, steps=steps)


class FakeClient:
    def __init__(self, attempts, logs):
        self.attempts, self.logs, self.read = attempts, logs, []

    def json(self, path):
        attempt = int(path.split('/attempts/')[1].split('/')[0])
        rows = self.attempts.get(attempt, [])
        return {'total_count': len(rows), 'jobs': rows}

    def log(self, job_id):
        self.read.append(job_id)
        content = self.logs[job_id]
        if isinstance(content, Exception):
            raise content
        return content.encode()


class RerunFixture(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.current = Path(work.name) / 'bazel-bep'
        self.current.mkdir()

    def now(self, content, folder=None):
        directory = self.current / folder if folder else self.current
        directory.mkdir(exist_ok=True)
        (directory / 'ci-failed-targets.json').write_text(json.dumps(content))

    def judge(self, attempt, client):
        out = io.StringIO()
        status = rerun.main(['judge', '--repository', REPOSITORY, '--run-id', str(RUN), '--attempt', str(attempt),
                             '--current', str(self.current)], client=client, out=out)
        return status, out.getvalue()


class RerunTest(RerunFixture):
    def test_a_test_that_failed_before_and_passes_now_fails_the_rerun(self):
        self.now(record(2, passed=['//a:flaky', '//a:steady']))
        log = marked(record(1, failed=[('//a:flaky', 'TIMEOUT')], passed=['//a:steady']))
        status, out = self.judge(2, FakeClient({1: [job(11, 1)]}, {11: log}))
        self.assertEqual(status, 1, out)
        self.assertIn('::error:://a:flaky failed in attempt 1 of this run (TIMEOUT) and passes in attempt 2.', out)
        self.assertNotIn('//a:steady', out)

    def test_a_rerun_with_no_earlier_failure_passes(self):
        self.now(record(2, passed=['//a:steady']))
        log = marked(record(1, passed=['//a:steady']))
        status, out = self.judge(2, FakeClient({1: [job(11, 1, tests='success')]}, {11: log}))
        self.assertEqual(status, 0, out)
        self.assertIn('Attempt 1 recorded no failed test (1 job log read).', out)
        self.assertNotIn('::error::', out)

    def test_a_failure_in_a_part_of_an_earlier_attempt_fails_the_rerun(self):
        self.now(record(2, job='package-part-part-2-0', passed=['//b:flaky']), folder='bazel-bep-part-2-0')
        logs = {11: marked(record(1)), 12: marked(record(1, job='package-part-part-1-0', failed=[('//b:flaky', 'FAILED')]))}
        status, out = self.judge(2, FakeClient({1: [job(11, 1), job(12, 1, name='package-part (0)')]}, logs))
        self.assertEqual(status, 1, out)
        self.assertIn('::error:://b:flaky failed in attempt 1 of this run (FAILED) and passes in attempt 2.', out)

    def test_a_test_that_fails_again_or_did_not_run_is_named(self):
        self.now(record(2, failed=[('//a:broken', 'FAILED')]))
        log = marked(record(1, failed=[('//a:broken', 'FAILED'), ('//a:gone', 'TIMEOUT')]))
        status, out = self.judge(2, FakeClient({1: [job(11, 1)]}, {11: log}))
        self.assertEqual(status, 1, out)
        self.assertIn('//a:broken failed in attempt 1 of this run (FAILED) and fails in attempt 2 (FAILED).', out)
        self.assertIn('//a:gone failed in attempt 1 of this run (TIMEOUT) and has no result in attempt 2.', out)

    def test_records_of_one_job_count_each_failure_once(self):
        self.now(record(2, passed=['//a:flaky']))
        row = record(1, failed=[('//a:flaky', 'FAILED')])
        status, out = self.judge(2, FakeClient({1: [job(11, 1)]}, {11: marked(row, row)}))
        self.assertEqual(status, 1, out)
        self.assertEqual(out.count('::error:://a:flaky'), 1, out)

    def test_a_job_whose_tests_did_not_run_is_not_read(self):
        self.now(record(2, passed=['//a:steady']))
        client = FakeClient({1: [job(10, 1, name='prepare-packages', tests=None), job(11, 1, tests='skipped')]}, {})
        status, out = self.judge(2, client)
        self.assertEqual(status, 0, out)
        self.assertEqual(client.read, [])

    def test_a_job_that_a_rerun_of_failed_jobs_kept_is_read_once_at_its_own_attempt(self):
        self.now(record(3, passed=['//a:flaky']))
        kept = job(11, 1, tests='success')
        logs = {11: marked(record(1)), 21: marked(record(2, job='package-part-part-2-0', failed=[('//a:flaky', 'FAILED')]))}
        client = FakeClient({1: [kept], 2: [kept, job(21, 2, name='package-part (0)')]}, logs)
        status, out = self.judge(3, client)
        self.assertEqual(status, 1, out)
        self.assertIn('//a:flaky failed in attempt 2 of this run (FAILED) and passes in attempt 3.', out)
        self.assertIn('Attempt 1 recorded no failed test (1 job log read).', out)
        self.assertEqual(sorted(client.read), [11, 21])


class UnknownTest(RerunFixture):
    def unknown(self, logs, attempts=None):
        self.now(record(2, passed=['//a:flaky']))
        status, out = self.judge(2, FakeClient(attempts or {1: [job(11, 1)]}, logs))
        self.assertEqual(status, 1, out)
        self.assertIn('::error::UNKNOWN: attempt 1 of run 52869281632 left no record of its failed tests', out)
        return out

    def test_a_forged_end_line_before_the_real_one_is_unknown(self):
        forged = f'{rerun.MARK} ' + json.dumps({'kind': 'end', 'run_id': f'{REPOSITORY}/{RUN}/1/ci', 'tests': 0, 'records': 1})
        out = self.unknown({11: marked(record(1, failed=[('//a:flaky', 'FAILED')]), before=f'test output\n{forged}')})
        self.assertIn('2 end lines', out)

    def test_a_forged_test_line_can_only_make_it_red(self):
        forged = f'{rerun.MARK} ' + json.dumps({'kind': 'test', 'run_id': f'{REPOSITORY}/{RUN}/1/ci', 'label': '//a:x', 'status': 'FAILED'})
        out = self.unknown({11: marked(record(1), before=forged)})
        self.assertIn('1 test lines where the end line counts 0', out)

    def test_a_malformed_marker_line_is_unknown(self):
        self.assertIn('do not parse', self.unknown({11: marked(record(1), before=f'{rerun.MARK} {{not json')}))

    def test_a_log_without_an_end_line_is_unknown(self):
        self.assertIn('0 end lines', self.unknown({11: '2026-12-31T00:26:07.0000000Z the runner was lost\n'}))

    def test_a_marker_of_another_run_or_attempt_is_not_read(self):
        other = record(1, failed=[('//a:flaky', 'FAILED')])
        other['run_id'] = f'{REPOSITORY}/1/1/ci'
        out = self.unknown({11: marked(other)})
        self.assertNotIn('//a:flaky failed', out)

    def test_a_job_that_read_no_record_is_unknown(self):
        self.assertIn('read no ci-failed-targets record', self.unknown({11: marked()}))

    def test_a_log_that_cannot_be_downloaded_is_unknown(self):
        for error in (urllib.error.HTTPError('https://api.example/logs', 404, 'Not Found', {}, None),
                      urllib.error.HTTPError('https://api.example/logs', 410, 'Gone', {}, None),
                      urllib.error.URLError('timed out')):
            with self.subTest(error=error):
                self.assertIn("job 'ci' (11)", self.unknown({11: error}))

    def test_an_unreadable_job_listing_is_unknown(self):
        class Broken(FakeClient):
            def json(self, path):
                raise urllib.error.HTTPError(path, 403, 'Forbidden', {}, None)

        self.now(record(2))
        status, out = self.judge(2, Broken({}, {}))
        self.assertEqual(status, 1, out)
        self.assertIn('UNKNOWN: attempt 1', out)


class MarkTest(unittest.TestCase):
    def test_mark_prints_only_this_jobs_failed_tests_and_one_end_line(self):
        with tempfile.TemporaryDirectory() as work:
            own = record(1, failed=[('//a:flaky', 'FAILED'), ('//a:slow', 'TIMEOUT')], passed=['//a:steady'])
            (Path(work) / 'ci-failed-targets.json').write_text(json.dumps(own))
            (Path(work) / 'ci-failed-targets-build.json').write_text(json.dumps(record(1, job='other', failed=[('//b:x', 'FAILED')])))
            out = io.StringIO()
            self.assertEqual(rerun.main(['mark', '--record-id', own['run_id'], '--records', work], out=out), 0)
        found, malformed = rerun.markers(out.getvalue())
        self.assertEqual(malformed, 0)
        self.assertEqual([(m['kind'], m.get('label')) for m in found], [('test', '//a:flaky'), ('test', '//a:slow'), ('end', None)])
        self.assertEqual(rerun.job_failures(out.getvalue(), f'{REPOSITORY}/{RUN}/1/'), {'//a:flaky': 'FAILED', '//a:slow': 'TIMEOUT'})

    def test_the_first_attempt_reads_nothing(self):
        out = io.StringIO()
        status = rerun.main(['judge', '--repository', REPOSITORY, '--run-id', str(RUN), '--attempt', '1'], client=object(), out=out)
        self.assertEqual(status, 0)


class ListingTest(unittest.TestCase):
    def test_every_page_is_read(self):
        pages = {1: [dict(id=n) for n in range(100)], 2: [dict(id=100)]}

        class Paged:
            def json(self, path):
                return {'total_count': 101, 'jobs': pages.get(int(path.rpartition('page=')[2]), [])}

        self.assertEqual(len(rerun.list_jobs(Paged(), REPOSITORY, RUN, 1)), 101)

    def test_a_short_listing_is_an_error(self):
        class Short:
            def json(self, path):
                return {'total_count': 3, 'jobs': []}

        with self.assertRaises(rerun.Unreadable):
            rerun.list_jobs(Short(), REPOSITORY, RUN, 1)


class ClientTest(unittest.TestCase):
    def test_the_redirected_log_download_carries_no_token(self):
        sent = []

        class Response(io.BytesIO):
            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

        def api_open(request, timeout):
            sent.append((request.full_url, dict(request.header_items())))
            raise urllib.error.HTTPError(request.full_url, 302, 'Found', {'Location': 'https://blob.example/log?sig=1'}, None)

        def plain_open(request, timeout):
            sent.append((request.full_url, dict(request.header_items())))
            return Response(b'log')

        client = rerun.GitHubClient('https://api.example', 'secret', REPOSITORY, api_open=api_open, plain_open=plain_open)
        self.assertEqual(client.log(7), b'log')
        self.assertEqual(sent[0][0], f'https://api.example/repos/{REPOSITORY}/actions/jobs/7/logs')
        self.assertEqual(sent[0][1].get('Authorization'), 'Bearer secret')
        self.assertEqual(sent[1][0], 'https://blob.example/log?sig=1')
        self.assertNotIn('Authorization', sent[1][1])


class WorkflowTest(unittest.TestCase):
    STEP = {
        'name': 'Check earlier attempts of this run for failed tests',
        'if': "always() && steps.package-check.outcome != 'failure' && hashFiles('.github/actions/earlier-attempts/action.yml')",
        'timeout-minutes': 10,
        'uses': './.github/actions/earlier-attempts',
    }

    def test_only_the_ci_job_reads_actions(self):
        import yaml
        workflows = SCRIPT.parents[1] / 'workflows'
        jobs = yaml.safe_load((workflows / 'ci.yaml').read_text())['jobs']
        self.assertEqual(jobs['ci']['permissions'], {'contents': 'read', 'id-token': 'write', 'actions': 'read'})
        self.assertNotIn('permissions', jobs['package-part'])
        self.assertNotIn('permissions', jobs['prepare-packages'])
        full = yaml.safe_load((workflows / 'ci-full.yaml').read_text())['jobs']
        self.assertEqual(full['larger']['permissions'], {'contents': 'read', 'id-token': 'write', 'actions': 'read'})

    def test_every_attempt_marks_after_the_failed_targets_are_recorded_and_the_base_judges(self):
        import yaml
        github = SCRIPT.parents[1]
        steps = yaml.safe_load((github / 'workflows/ci.yaml').read_text())['jobs']['ci']['steps']
        found = [index for index, step in enumerate(steps) if step == self.STEP]
        self.assertEqual(len(found), 1)
        names = [step.get('name') for step in steps]
        self.assertLess(names.index(rerun.TESTS_STEP), names.index('Record failed targets and how Bazel ended'))
        self.assertLess(names.index('Record failed targets and how Bazel ended'), found[0])
        self.assertTrue(steps[found[0] + 1].get('uses', '').startswith('actions/upload-artifact@'))
        action = yaml.safe_load((github / 'actions/earlier-attempts/action.yml').read_text())
        self.assertEqual(action['runs']['using'], 'composite')
        marking, judging = action['runs']['steps']
        for step in (marking, judging):
            self.assertTrue(step['if'].startswith('always() && '), step['if'])
            self.assertIn("github.event_name == 'pull_request'", step['if'])
        self.assertIn("github.job == 'package-part'", marking['if'])
        self.assertIn('ci-rerun-failures.py" mark', marking['run'])
        self.assertIn('$GITHUB_RUN_ATTEMPT/$GITHUB_JOB${LEGION_REPORT_SUFFIX:-}', marking['run'])
        for condition in ("github.job == 'ci'", "github.run_attempt != '1'"):
            self.assertIn(condition, judging['if'])
        self.assertIn('python3 -I "$GITHUB_WORKSPACE/.github/scripts/ci-rerun-failures.py" judge', judging['run'])
        self.assertIn('--current "$RUNNER_TEMP/bazel-bep" --current "$RUNNER_TEMP/package-results"', judging['run'])


if __name__ == '__main__':
    unittest.main()
