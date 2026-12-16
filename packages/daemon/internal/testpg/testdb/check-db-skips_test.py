import importlib.util
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).with_name('check-db-skips.py')
SKIP_MESSAGE_SOURCE = Path(__file__).with_name('testdb.go')
LABEL = '//packages/daemon/internal/record:record_check_states_test'
MARKER = 'LEGION_TEST_PG_DSN is unset. Use an isolated database'
REFUSAL = f'check-db-skips: {LABEL}: '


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
        self.log = self.root / 'inner.log'

    def run_guard(self, **env):
        given = {key: value for key, value in os.environ.items() if key != 'CI'}
        given.update(GO_TEST_WRAP_TESTV='1', TEST_TARGET='@@' + LABEL)
        given.update(env)
        given = {key: value for key, value in given.items() if value is not None}
        return subprocess.run(['python3', str(SCRIPT), str(self.log), '-test.paniconexit0', '-test.run', '^(TestX)$'],
                              capture_output=True, text=True, env=given)

    def assert_refused(self, verdict, reason, status=1):
        self.assertEqual(verdict.returncode, status, verdict.stderr)
        self.assertIn(REFUSAL + reason, verdict.stderr)

    def test_marker_starts_the_daemon_skip_message(self):
        marker = guard_marker()
        constant = re.search(r'^const SkipMessage = "([^"\n]*)', SKIP_MESSAGE_SOURCE.read_text(), re.M)
        self.assertEqual(constant[1][:len(marker)] if constant else None, marker,
                         f'the start of SkipMessage in {SKIP_MESSAGE_SOURCE}')

    def test_database_skip_fails(self):
        self.log.write_text(f'=== RUN   TestNeedsDatabase\n    db_test.go:5: {MARKER}\n--- SKIP: TestNeedsDatabase (0.00s)\nPASS\n')
        self.assert_refused(self.run_guard(), 'TestNeedsDatabase skipped because LEGION_TEST_PG_DSN is unset')

    def test_passing_test_printing_marker_passes(self):
        self.log.write_text(f'=== RUN   TestPrints\n    db_test.go:5: {MARKER}\n--- PASS: TestPrints (0.00s)\nPASS\n')
        self.assertEqual(self.run_guard().returncode, 0)

    def test_unrelated_skip_passes(self):
        self.log.write_text('=== RUN   TestOther\n    db_test.go:5: no git\n--- SKIP: TestOther (0.00s)\nPASS\n')
        self.assertEqual(self.run_guard().returncode, 0)

    def test_missing_log_fails(self):
        self.assert_refused(self.run_guard(), f"cannot read the test log: [Errno 2] No such file or directory: '{self.log}'", 2)

    def test_non_verbose_log_fails(self):
        self.log.write_text('PASS\n')
        self.assert_refused(self.run_guard(), 'no individual test results in the test log')

    def test_an_unwrapped_run_fails_in_ci_and_passes_elsewhere(self):
        self.log.write_text('PASS\n')
        self.assert_refused(self.run_guard(GO_TEST_WRAP_TESTV=None, CI='true'),
                            "GO_TEST_WRAP_TESTV is not 1, so the log holds no test's events", 2)
        elsewhere = self.run_guard(GO_TEST_WRAP_TESTV=None)
        self.assertEqual(elsewhere.returncode, 0, elsewhere.stderr)
        self.assertIn(REFUSAL + 'GO_TEST_WRAP_TESTV is not 1 outside CI', elsewhere.stderr)

    def test_actual_go_test_output(self):
        module = self.root / 'module'
        module.mkdir()
        (module / 'go.mod').write_text('module example.com/dbskip\n\ngo 1.22\n')
        (module / 'db_test.go').write_text('''package dbskip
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
        binary = self.root / 'dbskip.test'
        build = subprocess.run(['go', 'test', '-c', '-o', str(binary)], cwd=module, env=env,
                               capture_output=True, text=True, timeout=120)
        self.assertEqual(build.returncode, 0, build.stderr)
        # The plain verbose form, and the form rules_go's wrapper asks for under --config=ci.
        for verbose in ('-test.v', '-test.v=test2json'):
            for name, expected in [('TestMissingDB', 1), ('TestPrints', 0)]:
                with self.subTest(verbose=verbose, name=name):
                    go = subprocess.run([str(binary), verbose, '-test.run', '^' + name + '$'],
                                        cwd=module, env=env, capture_output=True, timeout=120)
                    self.assertEqual(go.returncode, 0, go.stderr)
                    self.log.write_bytes(go.stdout)
                    verdict = self.run_guard()
                    if expected:
                        self.assert_refused(verdict, f'{name} skipped because LEGION_TEST_PG_DSN is unset')
                    else:
                        self.assertEqual(verdict.returncode, 0, verdict.stderr)


if __name__ == '__main__':
    unittest.main(verbosity=2)
