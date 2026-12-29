import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

SCRIPT = Path(__file__).with_name("bazel-cache-reuse.py")
A, B, C, D, E, OTHER = (letter * 64 for letter in "abcdef")
DAY = 86_400


class CacheReuseTest(unittest.TestCase):
    def setUp(self):
        self.directory = self.enterContext(tempfile.TemporaryDirectory())
        self.command = [sys.executable, str(SCRIPT), "--day", "1970-01-01"]

    def trace(self, name, rows, *, run="github:1", job="1:ci", scope="shared", pending=0, truncated=False):
        path = Path(self.directory, name)
        header = {"format": 1, "run": run, "job": job, "scope": scope, "queue_pending": pending, "truncated": truncated}
        path.write_text("".join(json.dumps(row) + "\n" for row in [header, *rows]))
        return path

    def report(self, *traces, through="1970-01-09T00:00:00Z"):
        return json.loads(subprocess.check_output([*self.command, "--observed-through", through, "--complete", *traces]))

    def test_two_hosted_jobs_in_the_same_run(self):
        writer = self.trace("writer", [[0, "size", A, 40], [0, "size", B, 148], [0, "size", C, 263],
                                       [1, "put", A, None], [1, "put", B, None], [1, "put", C, None],
                                       [1, "ac_put", B, None]], job="1:write")
        reader = self.trace("reader", [[121, "ac_get", B, None], [121, "get", A, None],
                                       [121, "read", A, 40], [122, "read", A, 40]], job="1:read")
        result = self.report(writer, reader)
        self.assertEqual(result["cohort_cas_distinct_keys"], 3)
        self.assertEqual(result["cohort_ac_uploads"], 1)
        self.assertEqual(result["logical_size_known_bytes"], 451)
        self.assertEqual(result["readership"].get("read"), {"keys": 1, "known_bytes": 40, "unknown_size_keys": 0, "uploads": 1})
        self.assertEqual(result["observed_unread_known_logical_byte_share_interval"], [411 / 451, 411 / 451])
        self.assertEqual(result["scope"], "github_ci_only")

    def test_a_new_attempt_counts_but_a_same_job_retry_does_not(self):
        writer = self.trace("writer", [[0, "size", A, 100], [1, "put", A, None], [2, "get", A, None], [2, "read", A, 100]])
        self.assertEqual(self.report(writer)["observed_unread_key_share_interval"], [1.0, 1.0])
        self.assertEqual(self.report(writer)["decision"], "FAIL")
        reader = self.trace("rerun", [[3, "read", A, 100]], job="2:ci")
        self.assertEqual(self.report(writer, reader)["observed_unread_key_share_interval"], [0.0, 0.0])
        self.assertEqual(self.report(writer, reader)["decision"], "PASS")

    def test_unknown_sizes_repeated_writes_and_late_reads(self):
        writer = self.trace("writer", [[0, "size", A, 100], [0, "size", B, 100], [0, "size", C, 200],
                                       [1, "put", A, None], [1, "put", A, None], [1, "put", B, None],
                                       [1, "put", C, None], [1, "put", D, None], [1, "put", E, None],
                                       [5, "read", B, 100], [1, "ac_put", OTHER, None]])
        reader = self.trace("reader", [[3, "read", A, 100], [7, "get", C, None], [8, "read", D, None],
                                       [2 + 7 * DAY, "read", B, 100], [6, "read", OTHER, 20]], run="github:2")
        result = self.report(writer, reader)
        self.assertEqual(result["cohort_cas_uploads"], 6)
        self.assertEqual(result["cohort_cas_distinct_keys"], 5)
        self.assertEqual(result["logical_size_unknown_keys"], 2)
        self.assertEqual(result["observed_unread_key_share_interval"], [0.4, 0.6])
        self.assertEqual(result["observed_unread_known_logical_byte_share_interval"], [0.25, 0.75])
        self.assertEqual(result["observed_all_logical_byte_share_interval"], [None, None])
        cap = 4 * 1024**2
        self.assertEqual(result["sensitivity_unread_logical_byte_share_if_unknown_keys_at_most_4_mib"],
                         [100 / (400 + cap), (300 + cap) / (400 + cap)])
        self.assertEqual(result["decision"], "UNKNOWN")

    def test_same_second_or_backend_only_read_remains_possible(self):
        writer = self.trace("writer", [[0, "size", A, 100], [0, "size", B, 100], [1, "put", A, None], [1, "put", B, None]])
        reader = self.trace("reader", [[1, "read", A, 100], [2, "get", B, None]], run="github:2")
        result = self.report(writer, reader)
        self.assertEqual(result["readership"]["possible"]["keys"], 2)
        self.assertEqual(result["observed_unread_key_share_interval"], [0.0, 1.0])
        self.assertEqual(result["decision"], "UNKNOWN")

    def test_missing_partial_or_immature_evidence_cannot_pass(self):
        writer = self.trace("writer", [[0, "size", A, 100], [1, "put", A, None]])
        for flags in ({"pending": 1}, {"truncated": True}):
            with self.subTest(flags=flags):
                reader = self.trace("reader", [[2, "read", A, 100]], run="github:2", **flags)
                result = self.report(writer, reader)
                self.assertFalse(result["complete_and_mature"])
                self.assertEqual(result["decision"], "UNKNOWN")
        reader = self.trace("reader", [[2, "read", A, 100]], run="github:2")
        self.assertEqual(self.report(writer, reader, Path(self.directory, "missing"))["decision"], "UNKNOWN")
        self.assertEqual(self.report(writer, reader, through="1970-01-02T00:00:00Z")["decision"], "UNKNOWN")

    def test_excluded_namespace_and_duplicate_input(self):
        writer = self.trace("writer", [[0, "size", A, 100], [1, "put", A, None]])
        reader = self.trace("reader", [[2, "read", A, 100]], run="github:2", scope="scratch")
        self.assertEqual(self.report(writer, reader)["observed_unread_key_share_interval"], [1.0, 1.0])
        completed = subprocess.run([*self.command, "--observed-through", "1970-01-09T00:00:00Z", writer, writer],
                                   capture_output=True, text=True)
        self.assertNotEqual(completed.returncode, 0)
        self.assertIn("duplicate trace", completed.stderr)
