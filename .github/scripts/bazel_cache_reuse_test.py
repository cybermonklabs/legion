import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

SCRIPT = Path(__file__).with_name("bazel-cache-reuse.py")
A, B, C, D, E, OTHER = (letter * 64 for letter in "abcdef")
DAY = 86_400
UPLOADS_COMPLETE = {
    "upload_quiescence_confirmed": True,
    "dropped_uploads": 0,
    "failed_uploads": 0,
    "action_upload_accounting_ambiguous": False,
}


class CacheReuseTest(unittest.TestCase):
    def setUp(self):
        self.directory = self.enterContext(tempfile.TemporaryDirectory())
        self.command = [sys.executable, str(SCRIPT), "--day", "1970-01-01"]

    def trace(self, name, rows, *, run="github:1", job="1:ci", scope="shared", pending=0, truncated=False, **accounting):
        path = Path(self.directory, name)
        header = {"format": 1, "run": run, "job": job, "scope": scope, "queue_pending": pending, "truncated": truncated}
        header.update(accounting)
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
        self.assertEqual(result["readership"], {
            "unobserved": {"keys": 3, "known_bytes": 451, "unknown_size_keys": 0, "uploads": 3},
        })
        self.assertEqual(result["observed_event_counts"]["read"], 2)
        self.assertEqual(result["observed_unread_known_logical_byte_share_interval"], [0.0, 1.0])
        self.assertEqual(result["scope"], "github_ci_only")

    def test_a_retry_in_the_same_run_does_not_count(self):
        writer = self.trace("writer", [[0, "size", A, 100], [1, "put", A, None], [2, "get", A, None], [2, "read", A, 100]])
        reader = self.trace("rerun", [[3, "read", A, 100]], job="2:ci")
        result = self.report(writer, reader)
        self.assertEqual(result["readership"], {
            "unobserved": {"keys": 1, "known_bytes": 100, "unknown_size_keys": 0, "uploads": 1},
        })
        self.assertEqual(result["observed_event_counts"]["read"], 2)

    def test_a_later_run_with_proxy_completion_has_no_confirmed_client_read(self):
        writer = self.trace("writer", [[0, "size", A, 100], [1, "put", A, None]], **UPLOADS_COMPLETE)
        for size in (None, 100):
            with self.subTest(reported_size=size):
                reader = self.trace("reader", [[2, "read", A, size]], run="github:2", **UPLOADS_COMPLETE)
                result = self.report(writer, reader)
                self.assertEqual(result["readership"], {
                    "possible": {"keys": 1, "known_bytes": 100, "unknown_size_keys": 0, "uploads": 1},
                })
                self.assertEqual(result["observed_event_counts"]["read"], 1)
                self.assertTrue(result["trace_inventory_complete_and_mature"])
                self.assertFalse(result["complete_and_mature"])
                self.assertEqual(result["client_read_coverage"], "UNKNOWN")
                self.assertEqual(result["decision"], "UNKNOWN")

    def test_a_conflicting_read_size_does_not_match_the_write(self):
        writer = self.trace("writer", [[0, "size", A, 100], [1, "put", A, None]])
        reader = self.trace("reader", [[2, "read", A, 99]], run="github:2")
        result = self.report(writer, reader)
        self.assertEqual(result["observed_event_counts"]["read"], 1)
        self.assertEqual(result["readership"], {
            "unobserved": {"keys": 1, "known_bytes": 100, "unknown_size_keys": 0, "uploads": 1},
        })

    def test_each_upload_has_its_own_followup_window(self):
        first = self.trace("first", [[0, "size", A, 100], [1, "put", A, None]])
        second = self.trace("second", [[10, "put", A, None]], run="github:2")
        reader = self.trace("reader", [[7 * DAY + 2, "read", A, 100]], run="github:3")
        result = self.report(first, second, reader)
        self.assertEqual(result["cohort_cas_distinct_keys"], 1)
        self.assertEqual(result["cohort_cas_uploads"], 2)
        self.assertEqual(result["readership"], {
            "possible": {"keys": 1, "known_bytes": 100, "unknown_size_keys": 0, "uploads": 1},
            "unobserved": {"keys": 0, "known_bytes": 0, "unknown_size_keys": 0, "uploads": 1},
        })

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
        self.assertEqual(result["readership"], {
            "possible": {"keys": 3, "known_bytes": 300, "unknown_size_keys": 1, "uploads": 4},
            "unobserved": {"keys": 2, "known_bytes": 100, "unknown_size_keys": 1, "uploads": 2},
        })
        self.assertEqual(result["observed_unread_key_share_interval"], [0.0, 1.0])
        self.assertEqual(result["observed_unread_known_logical_byte_share_interval"], [0.0, 1.0])
        self.assertEqual(result["observed_all_logical_byte_share_interval"], [None, None])
        self.assertEqual(result["sensitivity_unread_logical_byte_share_if_unknown_keys_at_most_4_mib"], [0.0, 1.0])
        self.assertEqual(result["decision"], "UNKNOWN")

    def test_reads_and_lookups_must_be_after_the_upload_second(self):
        writer = self.trace("writer", [[0, "size", A, 100], [0, "size", B, 100], [0, "size", C, 100],
                                       [1, "put", A, None], [1, "put", B, None], [1, "put", C, None]])
        reader = self.trace("reader", [[1, "read", A, 100], [1, "get", B, None], [2, "get", C, None]], run="github:2")
        result = self.report(writer, reader)
        self.assertEqual(result["readership"], {
            "possible": {"keys": 1, "known_bytes": 100, "unknown_size_keys": 0, "uploads": 1},
            "unobserved": {"keys": 2, "known_bytes": 200, "unknown_size_keys": 0, "uploads": 2},
        })
        self.assertEqual(result["observed_event_counts"]["read"], 1)
        self.assertEqual(result["observed_event_counts"]["get"], 2)
        self.assertEqual(result["observed_unread_key_share_interval"], [0.0, 1.0])
        self.assertEqual(result["decision"], "UNKNOWN")

    def test_missing_partial_or_immature_evidence_cannot_pass(self):
        writer = self.trace("writer", [[0, "size", A, 100], [1, "put", A, None]], **UPLOADS_COMPLETE)
        for flags in ({"pending": 1}, {"pending": None}, {"pending": False},
                      {"truncated": True}, {"truncated": None}, {"upload_quiescence_confirmed": False},
                      {"upload_quiescence_confirmed": 1}, {"dropped_uploads": 1}, {"dropped_uploads": False},
                      {"failed_uploads": 1}, {"failed_uploads": 0.0}, {"action_upload_accounting_ambiguous": True}):
            with self.subTest(flags=flags):
                reader = self.trace("reader", [[2, "read", A, 100]], run="github:2", **(UPLOADS_COMPLETE | flags))
                result = self.report(writer, reader)
                self.assertEqual(result["coverage"]["partial_files"], 1)
                self.assertFalse(result["trace_inventory_complete_and_mature"])
                self.assertEqual(result["decision"], "UNKNOWN")
        reader = self.trace("reader", [[2, "read", A, 100]], run="github:2", **UPLOADS_COMPLETE)
        for result in (self.report(writer, reader, Path(self.directory, "missing")),
                       self.report(writer, reader, through="1970-01-02T00:00:00Z")):
            self.assertFalse(result["trace_inventory_complete_and_mature"])
            self.assertEqual(result["decision"], "UNKNOWN")

    def test_zero_pending_without_quiescence_leaves_inventory_unknown(self):
        upload_counts = dict(UPLOADS_COMPLETE)
        del upload_counts["upload_quiescence_confirmed"]
        writer = self.trace("writer", [[0, "size", A, 100], [1, "put", A, None]], **upload_counts)
        reader = self.trace("reader", [[2, "read", A, 100]], run="github:2", **UPLOADS_COMPLETE)
        result = self.report(writer, reader)
        self.assertEqual(result["logical_size_known_bytes"], 100)
        self.assertEqual(result["coverage"]["partial_files"], 1)
        self.assertFalse(result["trace_inventory_complete_and_mature"])
        self.assertEqual(result["decision"], "UNKNOWN")

    def test_excluded_namespace_and_duplicate_input(self):
        writer = self.trace("writer", [[0, "size", A, 100], [1, "put", A, None]], **UPLOADS_COMPLETE)
        reader = self.trace("reader", [[2, "read", A, 100]], run="github:2", scope="scratch")
        result = self.report(writer, reader)
        self.assertEqual(result["coverage"]["excluded_scope"], 1)
        self.assertTrue(result["trace_inventory_complete_and_mature"])
        self.assertEqual(result["readership"], {
            "unobserved": {"keys": 1, "known_bytes": 100, "unknown_size_keys": 0, "uploads": 1},
        })
        completed = subprocess.run([*self.command, "--observed-through", "1970-01-09T00:00:00Z", writer, writer],
                                   capture_output=True, text=True)
        self.assertNotEqual(completed.returncode, 0)
        self.assertIn("duplicate trace", completed.stderr)

    def test_invalid_scopes_prevent_complete_inventory(self):
        writer = self.trace("writer", [[0, "size", A, 100], [1, "put", A, None]], **UPLOADS_COMPLETE)
        scratch = self.trace("scratch", [[2, "read", A, 100]], run="github:2", scope="scratch")
        invalid_traces = [
            self.trace(f"invalid-{index}", [[2, "read", A, 100]], run="github:3", scope=scope, **UPLOADS_COMPLETE)
            for index, scope in enumerate((None, "", "foreign", False, 1, [], {}))
        ]
        missing_scope = Path(self.directory, "missing-scope")
        missing_scope.write_text(json.dumps({
            "format": 1, "run": "github:3", "job": "1:ci", "queue_pending": 0, "truncated": False,
            **UPLOADS_COMPLETE,
        }) + "\n")

        for invalid in [*invalid_traces, missing_scope]:
            with self.subTest(trace=invalid.name):
                result = self.report(scratch, invalid, writer)
                self.assertFalse(result["trace_inventory_complete_and_mature"])
                self.assertEqual(result["coverage"]["invalid_scope_files"], 1)
                self.assertEqual(result["coverage"]["excluded_scope"], 1)
                self.assertEqual(result["coverage"]["shared_files"], 1)
                self.assertEqual(result["observed_event_counts"], {"put": 1, "size": 1})
                self.assertEqual(result["logical_size_known_bytes"], 100)
                self.assertEqual(result["decision"], "UNKNOWN")
