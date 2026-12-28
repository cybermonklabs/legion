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

    def trace(self, name, rows, *, run="github:1", job="1:ci", scope="shared", pending=0, dropped=0,
              failed=0, truncated=False):
        path = Path(self.directory, name)
        header = {"format": 1, "run": run, "job": job, "scope": scope, "queue_pending": pending,
                  "dropped_uploads": dropped, "failed_uploads": failed, "truncated": truncated}
        path.write_text("".join(json.dumps(row) + "\n" for row in [header, *rows]))
        return path

    def report(self, *traces, through="1970-01-09T00:00:00Z", expected=None, manifest=True):
        args = [*self.command, "--observed-through", through, "--complete"]
        if manifest:
            if expected is None:
                expected = []
                for trace in traces:
                    if trace.is_file():
                        metadata = json.loads(trace.read_text().splitlines()[0])
                        if metadata["scope"] == "shared":
                            expected.append([metadata["run"], metadata["job"]])
            inventory = Path(self.directory, "expected.json")
            inventory.write_text(json.dumps(expected))
            args += ["--expected-jobs", inventory]
        return json.loads(subprocess.check_output([*args, *traces]))

    def test_two_jobs_in_the_same_run_do_not_count_as_later_reads(self):
        writer = self.trace("writer", [[0, "size", A, 40], [0, "size", B, 148], [0, "size", C, 263],
                                       [1, "put", A, None], [1, "put", B, None], [1, "put", C, None],
                                       [1, "ac_put", B, None]], job="1:write")
        reader = self.trace("reader", [[121, "ac_get", B, None], [121, "get", A, None],
                                       [121, "read", A, 40], [122, "read", A, 40]], job="1:read")
        result = self.report(writer, reader)
        self.assertEqual(result["cohort_cas_distinct_keys"], 3)
        self.assertEqual(result["cohort_ac_uploads"], 1)
        self.assertEqual(result["logical_size_known_bytes"], 451)
        self.assertEqual(result["readership"]["unread"]["known_bytes"], 451)
        self.assertEqual(result["observed_unread_known_logical_byte_share_interval"], [1.0, 1.0])
        self.assertEqual(result["scope"], "github_hosted_cas")

    def test_a_distinct_run_counts_but_a_retry_of_the_same_run_does_not(self):
        writer = self.trace("writer", [[0, "size", A, 100], [1, "put", A, None], [2, "get", A, None], [2, "read", A, 100]])
        self.assertEqual(self.report(writer)["observed_unread_key_share_interval"], [1.0, 1.0])
        self.assertEqual(self.report(writer)["decision"], "FAIL")
        retry = self.trace("retry", [[3, "read", A, 100]], job="2:ci")
        self.assertEqual(self.report(writer, retry)["observed_unread_key_share_interval"], [1.0, 1.0])
        reader = self.trace("later", [[4, "read", A, 100]], run="github:2")
        self.assertEqual(self.report(writer, reader)["observed_unread_key_share_interval"], [0.0, 0.0])
        self.assertEqual(self.report(writer, reader)["decision"], "PASS")

    def test_a_read_between_uploads_does_not_count_for_the_second_upload(self):
        first = self.trace("first", [[0, "size", A, 100], [1, "put", A, None]])
        reader = self.trace("reader", [[2, "read", A, 100]], run="github:2")
        second = self.trace("second", [[3, "put", A, None]], run="github:3")
        result = self.report(first, reader, second, expected=[["github:1", "1:ci"], ["github:2", "1:ci"], ["github:3", "1:ci"]])
        self.assertEqual(result["cohort_cas_uploads"], 2)
        self.assertEqual(result["cohort_cas_distinct_keys"], 1)
        self.assertEqual(result["logical_size_known_bytes"], 200)
        self.assertEqual(result["readership"]["read"]["keys"], 1)
        self.assertEqual(result["readership"]["unread"]["keys"], 0)
        self.assertEqual(result["readership"]["read"]["uploads"], 1)
        self.assertEqual(result["readership"]["unread"]["uploads"], 1)
        self.assertEqual(result["observed_unread_key_share_interval"], [0.0, 0.0])
        self.assertEqual(result["readership"]["read"]["known_bytes"], 100)
        self.assertEqual(result["readership"]["unread"]["known_bytes"], 100)
        self.assertEqual(result["observed_unread_known_logical_byte_share_interval"], [0.5, 0.5])
        self.assertEqual(result["decision"], "FAIL")

        later = self.trace("later", [[4, "read", A, 100]], run="github:4")
        result = self.report(first, reader, second, later)
        self.assertEqual(result["readership"]["read"]["uploads"], 2)
        self.assertEqual(result["observed_unread_known_logical_byte_share_interval"], [0.0, 0.0])
        self.assertEqual(result["decision"], "PASS")

    def test_unknown_sizes_repeated_writes_and_late_reads(self):
        writer = self.trace("writer", [[0, "size", A, 100], [0, "size", B, 100], [0, "size", C, 200],
                                       [1, "put", A, None], [1, "put", A, None], [1, "put", B, None],
                                       [1, "put", C, None], [1, "put", D, None], [1, "put", D, None], [1, "put", E, None],
                                       [5, "read", B, 100], [1, "ac_put", OTHER, None]])
        reader = self.trace("reader", [[3, "read", A, 100], [7, "get", C, None], [8, "read", D, None],
                                       [2 + 7 * DAY, "read", B, 100], [6, "read", OTHER, 20]], run="github:2")
        result = self.report(writer, reader)
        self.assertEqual(result["cohort_cas_uploads"], 7)
        self.assertEqual(result["cohort_cas_distinct_keys"], 5)
        self.assertEqual(result["logical_size_unknown_keys"], 2)
        self.assertEqual(result["logical_size_unknown_uploads"], 3)
        self.assertEqual(result["observed_unread_key_share_interval"], [0.4, 0.8])
        self.assertEqual(result["observed_unread_known_logical_byte_share_interval"], [0.2, 0.6])
        self.assertEqual(result["observed_all_logical_byte_share_interval"], [None, None])
        cap = 4 * 1024**2
        self.assertEqual(result["sensitivity_unread_logical_byte_share_if_unknown_keys_at_most_4_mib"],
                         [100 / (500 + 2 * cap), (300 + 3 * cap) / (500 + 3 * cap)])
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
        for flags in ({"pending": 1}, {"dropped": 1}, {"failed": 1}, {"truncated": True}):
            with self.subTest(flags=flags):
                reader = self.trace("reader", [[2, "read", A, 100]], run="github:2", **flags)
                result = self.report(writer, reader)
                self.assertFalse(result["complete_and_mature"])
                self.assertEqual(result["decision"], "UNKNOWN")
        reader = self.trace("reader", [[2, "read", A, 100]], run="github:2")
        self.assertEqual(self.report(writer, reader, Path(self.directory, "missing"))["decision"], "UNKNOWN")
        self.assertEqual(self.report(writer, reader, through="1970-01-02T00:00:00Z")["decision"], "UNKNOWN")

    def test_legacy_upload_accounting_is_diagnostic_only(self):
        writer = Path(self.directory, "legacy")
        writer.write_text("".join(json.dumps(row) + "\n" for row in [
            {"format": 1, "run": "github:1", "job": "1:ci", "scope": "shared",
             "queue_pending": 0, "truncated": False},
            [0, "size", A, 100], [1, "put", A, None],
        ]))
        reader = self.trace("reader", [[2, "read", A, 100]], run="github:2")
        result = self.report(writer, reader, expected=[["github:1", "1:ci"], ["github:2", "1:ci"]])
        self.assertEqual(result["readership"]["read"]["known_bytes"], 100)
        self.assertEqual(result["coverage"]["partial_files"], 1)
        self.assertEqual(result["decision"], "UNKNOWN")

    def test_expected_inventory_is_independent_of_trace_arrivals(self):
        writer = self.trace("writer", [[0, "size", A, 100], [1, "put", A, None]],
                            job="2:main-cache:daemon")
        part = self.trace("part", [[2, "get", A, None]], job="2:main-cache:web")
        reader = self.trace("reader", [[3, "read", A, 100]], run="github:2", job="1:test-target")
        ci = self.trace("ci", [], run="github:3")
        expected = [["github:1", "2:main-cache:daemon"], ["github:1", "2:main-cache:web"],
                    ["github:2", "1:test-target"], ["github:3", "1:ci"]]
        self.assertEqual(self.report(writer, part, reader, ci, expected=expected)["decision"], "PASS")
        for missing in ((), (Path(self.directory, "cache-access.jsonl"),)):
            result = self.report(writer, reader, ci, *missing, expected=expected)
            self.assertEqual(result["decision"], "UNKNOWN")
            self.assertEqual(result["coverage"]["missing_jobs"], 1)
        substituted = self.trace("other-part", [], job="2:main-cache:programs")
        result = self.report(writer, substituted, reader, ci, expected=expected)
        self.assertEqual(result["decision"], "UNKNOWN")
        self.assertEqual(result["coverage"]["unexpected_jobs"], 1)
        self.assertEqual(self.report(writer, reader, manifest=False)["decision"], "UNKNOWN")
        self.assertEqual(self.report(expected=[])["decision"], "UNKNOWN")

    def test_read_without_matching_size_or_after_own_write_is_only_possible(self):
        writer = self.trace("writer", [[0, "size", A, 100], [0, "size", B, 100],
                                       [1, "put", A, None], [1, "put", B, None]])
        reader = self.trace("reader", [[2, "put", B, None], [3, "read", A, None],
                                       [3, "read", B, 100]], run="github:2")
        result = self.report(writer, reader)
        self.assertEqual(result["readership"]["possible"]["keys"], 2)
        self.assertNotIn("read", result["readership"])

    def test_excluded_namespace_and_duplicate_input(self):
        writer = self.trace("writer", [[0, "size", A, 100], [1, "put", A, None]])
        reader = self.trace("reader", [[2, "read", A, 100]], run="github:2", scope="scratch")
        self.assertEqual(self.report(writer, reader)["observed_unread_key_share_interval"], [1.0, 1.0])
        coverage = self.report(writer, reader, expected=[["github:1", "1:ci"], ["github:2", "1:ci"]])
        self.assertEqual(coverage["coverage"]["missing_jobs"], 1)
        self.assertEqual(coverage["decision"], "UNKNOWN")
        completed = subprocess.run([*self.command, "--observed-through", "1970-01-09T00:00:00Z", writer, writer],
                                   capture_output=True, text=True)
        self.assertNotEqual(completed.returncode, 0)
        self.assertIn("duplicate trace", completed.stderr)
