import importlib.util
import io
import json
import tempfile
import unittest
import urllib.error
import zipfile
from pathlib import Path

SCRIPT = Path(__file__).absolute().with_name('ci-rerun-failures.py')
SPEC = importlib.util.spec_from_file_location('ci_rerun_failures', SCRIPT)
rerun = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(rerun)

REPOSITORY = 'cybermonklabs/legion'
RUN = 52532565245


def record(attempt, job='ci', failed=(), passed=(), built=()):
    """A ci-failed-targets record as ci-failed-targets.py writes it."""
    summaries = [dict(label=label, configuration='c', status=status) for label, status in failed]
    summaries += [dict(label=label, configuration='c', status='PASSED') for label in passed]
    rows = [dict(label=label, configuration='c', kind='test_failure', status=status, phase='test') for label, status in failed]
    rows += [dict(label=label, configuration='c', kind='build_failure', status='FAILED_TO_BUILD', phase='test') for label in built]
    return {
        'version': 1, 'producer': 'github-actions', 'run_id': f'{REPOSITORY}/{RUN}/{attempt}/{job}',
        'command': 'test', 'termination': 'exited', 'event_file': 'complete',
        'test_summaries': summaries, 'failed_targets': rows,
    }


def archive(**members):
    data = io.BytesIO()
    with zipfile.ZipFile(data, 'w') as written:
        for name, content in members.items():
            written.writestr(name.replace('__', '-') + '.json', json.dumps(content))
    return data.getvalue()


class FakeClient:
    def __init__(self, artifacts):
        # artifacts: list of (name, bytes or None for expired)
        self.artifacts = [dict(id=index + 1, name=name, expired=content is None)
                          for index, (name, content) in enumerate(artifacts)]
        self.contents = {index + 1: content for index, (_, content) in enumerate(artifacts)}
        self.downloaded = []

    def json(self, path):
        self.path = path
        return {'total_count': len(self.artifacts), 'artifacts': self.artifacts}

    def download(self, artifact):
        self.downloaded.append(artifact)
        return self.contents[artifact]


class RerunFixture(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.current = Path(work.name) / 'bazel-bep'
        self.current.mkdir()

    def now(self, content, name='ci-failed-targets.json', folder=None):
        directory = self.current / folder if folder else self.current
        directory.mkdir(exist_ok=True)
        (directory / name).write_text(json.dumps(content))

    def judge(self, attempt, client):
        out = io.StringIO()
        status = rerun.main(['--repository', REPOSITORY, '--run-id', str(RUN), '--attempt', str(attempt),
                             '--artifact', 'bazel-bep', '--current', str(self.current)], client=client, out=out)
        return status, out.getvalue()


class RerunTest(RerunFixture):
    def test_a_test_that_failed_before_and_passes_now_fails_the_rerun(self):
        self.now(record(2, passed=['//a:flaky', '//a:steady']))
        client = FakeClient([('bazel-bep', archive(ci__failed__targets=record(
            1, failed=[('//a:flaky', 'TIMEOUT')], passed=['//a:steady'])))])
        status, out = self.judge(2, client)
        self.assertEqual(status, 1, out)
        self.assertIn('::error:://a:flaky failed in attempt 1 of this run (TIMEOUT) and passes in attempt 2.', out)
        self.assertNotIn('//a:steady', out)

    def test_a_rerun_with_no_earlier_failure_passes(self):
        self.now(record(2, passed=['//a:flaky', '//a:steady']))
        client = FakeClient([('bazel-bep', archive(ci__failed__targets=record(1, passed=['//a:flaky', '//a:steady'])))])
        status, out = self.judge(2, client)
        self.assertEqual(status, 0, out)
        self.assertIn('Attempt 1 recorded no failed test (1 record read).', out)
        self.assertNotIn('::error::', out)

    def test_a_failure_in_a_part_of_an_earlier_attempt_fails_the_rerun(self):
        self.now(record(2, job='package-part-part-2-0', passed=['//b:flaky']), folder='bazel-bep-part-2-0')
        client = FakeClient([
            ('bazel-bep-part-1-0', archive(ci__failed__targets=record(1, job='package-part-part-1-0', failed=[('//b:flaky', 'FAILED')]))),
            ('bazel-bep-part-2-0', archive(ci__failed__targets=record(2, job='package-part-part-2-0', passed=['//b:flaky']))),
        ])
        status, out = self.judge(2, client)
        self.assertEqual(status, 1, out)
        self.assertIn('::error:://b:flaky failed in attempt 1 of this run (FAILED) and passes in attempt 2.', out)
        self.assertEqual(client.downloaded, [1], 'an artifact of the current attempt is not an earlier one')

    def test_a_test_that_fails_again_or_did_not_run_is_named(self):
        self.now(record(2, failed=[('//a:broken', 'FAILED')]))
        client = FakeClient([('bazel-bep', archive(ci__failed__targets=record(
            1, failed=[('//a:broken', 'FAILED'), ('//a:gone', 'TIMEOUT')])))])
        status, out = self.judge(2, client)
        self.assertEqual(status, 1, out)
        self.assertIn('//a:broken failed in attempt 1 of this run (FAILED) and fails in attempt 2 (FAILED).', out)
        self.assertIn('//a:gone failed in attempt 1 of this run (TIMEOUT) and has no result in attempt 2.', out)

    def test_an_earlier_attempt_without_a_record_is_unknown(self):
        self.now(record(3, passed=['//a:steady']))
        client = FakeClient([('bazel-bep', archive(ci__failed__targets=record(1, passed=['//a:steady'])))])
        status, out = self.judge(3, client)
        self.assertEqual(status, 1, out)
        self.assertIn('::error::UNKNOWN: attempt 2 of run 52532565245 left no record that this step could read.', out)

    def test_an_unreadable_or_expired_artifact_is_unknown(self):
        self.now(record(2, passed=['//a:steady']))
        for content in (b'not a zip', None):
            with self.subTest(content=content):
                status, out = self.judge(2, FakeClient([('bazel-bep', content)]))
                self.assertEqual(status, 1, out)
                self.assertIn('::error::UNKNOWN: attempt 1 of run 52532565245 left no record that this step could read.', out)
                self.assertIn('artifact bazel-bep (1)', out)

    def test_a_record_of_another_run_is_not_read(self):
        self.now(record(2, passed=['//a:steady']))
        other = record(1, failed=[('//a:flaky', 'FAILED')])
        other['run_id'] = f'{REPOSITORY}/1/1/ci'
        status, out = self.judge(2, FakeClient([('bazel-bep', archive(ci__failed__targets=other))]))
        self.assertEqual(status, 1, out)
        self.assertIn('UNKNOWN: attempt 1', out)
        self.assertNotIn('//a:flaky failed', out)

    def test_a_build_failure_before_is_a_warning(self):
        self.now(record(2, passed=['//a:steady']))
        client = FakeClient([('bazel-bep', archive(ci__failed__targets=record(1, built=['//a:compiled'])))])
        status, out = self.judge(2, client)
        self.assertEqual(status, 0, out)
        self.assertIn('::warning:://a:compiled failed to build in attempt 1 of this run; this step judges tests only.', out)

    def test_records_of_one_attempt_count_each_failure_once(self):
        self.now(record(2, passed=['//a:flaky']))
        row = record(1, failed=[('//a:flaky', 'FAILED')])
        client = FakeClient([('bazel-bep', archive(ci__failed__targets=row, ci__failed__targets__build=row))])
        status, out = self.judge(2, client)
        self.assertEqual(status, 1, out)
        self.assertEqual(out.count('::error:://a:flaky'), 1, out)


class ListingTest(unittest.TestCase):
    def test_every_page_is_read(self):
        pages = {1: [dict(id=n, name='bazel-bep', expired=False) for n in range(100)],
                 2: [dict(id=100, name='bazel-bep', expired=False)]}

        class Paged:
            def json(self, path):
                page = int(path.rpartition('page=')[2])
                return {'total_count': 101, 'artifacts': pages.get(page, [])}

        self.assertEqual(len(rerun.list_artifacts(Paged(), REPOSITORY, RUN)), 101)

    def test_a_short_listing_is_an_error(self):
        class Short:
            def json(self, path):
                return {'total_count': 3, 'artifacts': []}

        with self.assertRaises(rerun.Unreadable):
            rerun.list_artifacts(Short(), REPOSITORY, RUN)


class ClientTest(unittest.TestCase):
    def test_the_redirected_download_carries_no_token(self):
        sent = []

        class Response(io.BytesIO):
            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

        def api_open(request, timeout):
            sent.append(dict(request.header_items()))
            raise urllib.error.HTTPError(request.full_url, 302, 'Found', {'Location': 'https://blob.example/zip?sig=1'}, None)

        def plain_open(request, timeout):
            sent.append(dict(request.header_items()))
            self.assertEqual(request.full_url, 'https://blob.example/zip?sig=1')
            return Response(b'zip')

        client = rerun.GitHubClient('https://api.example', 'secret', api_open=api_open, plain_open=plain_open)
        self.assertEqual(client.download(7), b'zip')
        self.assertEqual(sent[0].get('Authorization'), 'Bearer secret')
        self.assertNotIn('Authorization', sent[1])


class WorkflowTest(unittest.TestCase):
    STEP = {
        'name': 'Check earlier attempts of this run for failed tests',
        'if': "hashFiles('.github/actions/earlier-attempts/action.yml')",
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

    def test_the_base_checkout_judges_after_the_failed_targets_are_recorded(self):
        import yaml
        github = SCRIPT.parents[1]
        steps = yaml.safe_load((github / 'workflows/ci.yaml').read_text())['jobs']['ci']['steps']
        found = [index for index, step in enumerate(steps) if step == self.STEP]
        self.assertEqual(len(found), 1)
        names = [step.get('name') for step in steps]
        self.assertLess(names.index('Record failed targets and how Bazel ended'), found[0])
        self.assertTrue(steps[found[0] + 1].get('uses', '').startswith('actions/upload-artifact@'))
        action = yaml.safe_load((github / 'actions/earlier-attempts/action.yml').read_text())
        self.assertEqual(action['runs']['using'], 'composite')
        [step] = action['runs']['steps']
        for condition in ("github.job == 'ci'", "github.event_name == 'pull_request'", "github.run_attempt != '1'"):
            self.assertIn(condition, step['if'])
        self.assertIn('python3 -I "$GITHUB_WORKSPACE/.github/scripts/ci-rerun-failures.py"', step['run'])
        self.assertIn('--current "$RUNNER_TEMP/bazel-bep" --current "$RUNNER_TEMP/package-results"', step['run'])


if __name__ == '__main__':
    unittest.main()
