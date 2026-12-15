import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).with_name('check-db-skips.py')
SKIP_MESSAGE_SOURCE = Path(__file__).absolute().parents[3] / 'packages/daemon/internal/testpg/testdb/testdb.go'
LABEL = '//packages/daemon/internal/record:record_check_states_test'
MARKER = 'LEGION_TEST_PG_DSN is unset. Use an isolated database'
REFUSAL = '::error::bazel-test: check-state database skip evidence: '


def guard_marker():
    spec = importlib.util.spec_from_file_location('check_db_skips', SCRIPT)
    guard = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(guard)
    return guard.MARKER


class GuardTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if not SCRIPT.is_file():
            raise FileNotFoundError(f'check-db-skips production implementation missing: {SCRIPT}')

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        (self.root / 'targets.txt').write_text(LABEL + '\n')

    def result(self, text, *, attempt=1, label=LABEL, log_exists=True):
        log = self.root / f'log-{attempt}'
        if log_exists:
            log.write_text(text)
        event = {'id': {'testResult': {'label': label, 'attempt': attempt}},
                 'testResult': {'status': 'PASSED', 'testActionOutput': [
                     {'name': 'test.log', 'uri': log.as_uri()}]}}
        with (self.root / 'bep.json').open('a') as out:
            out.write(json.dumps(event) + '\n')

    def run_guard(self):
        return subprocess.run(['python3', str(SCRIPT), str(self.root)], capture_output=True, text=True)

    def assert_refused(self, verdict, reason):
        self.assertEqual(verdict.returncode, 1, verdict.stderr)
        self.assertIn(REFUSAL + reason, verdict.stderr)

    def test_marker_starts_the_daemon_skip_message(self):
        marker = guard_marker()
        constant = re.search(r'^const SkipMessage = "([^"\n]*)', SKIP_MESSAGE_SOURCE.read_text(), re.M)
        self.assertEqual(constant[1][:len(marker)] if constant else None, marker,
                         f'the start of SkipMessage in {SKIP_MESSAGE_SOURCE}')

    def test_database_skip_fails(self):
        self.result(f'=== RUN   TestNeedsDatabase\n    db_test.go:5: {MARKER}\n--- SKIP: TestNeedsDatabase (0.00s)\nPASS\n')
        self.assert_refused(self.run_guard(), f'{LABEL}: TestNeedsDatabase skipped because LEGION_TEST_PG_DSN is unset')

    def test_passing_test_printing_marker_passes(self):
        self.result(f'=== RUN   TestPrints\n    db_test.go:5: {MARKER}\n--- PASS: TestPrints (0.00s)\nPASS\n')
        self.assertEqual(self.run_guard().returncode, 0)

    def test_unrelated_skip_passes(self):
        self.result('=== RUN   TestOther\n    db_test.go:5: no git\n--- SKIP: TestOther (0.00s)\nPASS\n')
        self.assertEqual(self.run_guard().returncode, 0)

    def test_missing_log_fails(self):
        self.result('', log_exists=False)
        log = self.root / 'log-1'
        self.assert_refused(self.run_guard(), f"[Errno 2] No such file or directory: '{log}'")

    def test_missing_result_fails(self):
        (self.root / 'bep.json').write_text('')
        self.assert_refused(self.run_guard(), f"no test result for ['{LABEL}']")

    def test_stale_attempt_is_ignored(self):
        self.result(f'=== RUN   TestOld\n    db_test.go:5: {MARKER}\n--- SKIP: TestOld (0.00s)\nPASS\n', attempt=1)
        self.result('=== RUN   TestNew\n--- PASS: TestNew (0.00s)\nPASS\n', attempt=2)
        self.assertEqual(self.run_guard().returncode, 0)

    def test_non_verbose_log_fails(self):
        self.result('PASS\n')
        self.assert_refused(self.run_guard(), f'{LABEL} run 1 shard 0: no individual test results in test.log')

    def test_actual_go_test_output(self):
        (self.root / 'go.mod').write_text('module example.com/dbskip\n\ngo 1.22\n')
        (self.root / 'db_test.go').write_text('''package dbskip
import ("os"; "testing")
func TestMissingDB(t *testing.T) {
    if os.Getenv("LEGION_TEST_PG_DSN") == "" {
        t.Skip("LEGION_TEST_PG_DSN is unset. Use an isolated database")
    }
}
func TestPrints(t *testing.T) {
    t.Log("LEGION_TEST_PG_DSN is unset. Use an isolated database")
}
''')
        env = dict(os.environ, GOMAXPROCS='2', GOFLAGS='-p=2', GOWORK='off')
        env.pop('LEGION_TEST_PG_DSN', None)
        for name, expected in [('TestMissingDB', 1), ('TestPrints', 0)]:
            with self.subTest(name=name):
                go = subprocess.run(['go', 'test', '-v', '-run', '^' + name + '$'],
                                    cwd=self.root, env=env, capture_output=True, text=True, timeout=120)
                self.assertEqual(go.returncode, 0, go.stderr)
                (self.root / 'bep.json').unlink(missing_ok=True)
                self.result(go.stdout)
                verdict = self.run_guard()
                if expected:
                    self.assert_refused(verdict, f'{LABEL}: {name} skipped because LEGION_TEST_PG_DSN is unset')
                else:
                    self.assertEqual(verdict.returncode, 0, verdict.stderr)

if __name__ == '__main__':
    unittest.main(verbosity=2)
