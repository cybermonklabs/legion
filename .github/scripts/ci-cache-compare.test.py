import importlib.util
import json
import tempfile
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location("ci_cache_compare", Path(__file__).with_name("ci-cache-compare.py"))
compare = importlib.util.module_from_spec(spec)
spec.loader.exec_module(compare)


class PairingTest(unittest.TestCase):
    def test_matches_target_across_legs_and_excludes_external(self):
        fresh = {"test-arm64": {"1": {"labels": ["//p:a", "//p:external"]}}}
        cached = {"test-arm64": {"2": {"labels": ["//p:a", "//p:external"]}}}
        tags = {"//p:a": [], "//p:external": ["external"]}
        pairs, problems = compare.pair(fresh, cached, tags)
        self.assertEqual(problems, [])
        self.assertEqual(pairs, {("test-arm64", "1", "2"): ["//p:a"]})

    def test_missing_or_reassigned_cache_entry_is_named(self):
        fresh = {"test-arm64": {"1": {"labels": ["//p:missing", "//p:moved"]}}}
        cached = {"test-x86_64": {"1": {"labels": ["//p:moved"]}}}
        pairs, problems = compare.pair(fresh, cached, {"//p:missing": [], "//p:moved": []})
        self.assertEqual(pairs, {})
        self.assertTrue(any("//p:missing" in problem for problem in problems))
        self.assertTrue(any("//p:moved" in problem for problem in problems))

    def test_missing_tags_are_not_a_cacheable_pass(self):
        fresh = {"test-arm64": {"1": {"labels": ["//p:unknown"]}}}
        pairs, problems = compare.pair(fresh, fresh, {})
        self.assertEqual(pairs, {})
        self.assertTrue(any("//p:unknown" in problem for problem in problems))

    def test_loads_only_configured_test_tags(self):
        events = [
            {"id": {"targetConfigured": {"label": "//p:a"}}, "configured": {"targetKind": "sh_test rule", "tag": ["external"]}},
            {"id": {"targetConfigured": {"label": "//p:b"}}, "configured": {"targetKind": "go_test rule"}},
        ]
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / "bep.json"
            path.write_text("".join(json.dumps(event) + "\n" for event in events))
            self.assertEqual(compare.read_tags(path), {"//p:a": ["external"], "//p:b": []})

    def test_records_cached_and_executed_attempts(self):
        events = [
            {"id": {"testResult": {"label": "//p:a"}}, "testResult": {"cachedLocally": True}},
            {"id": {"testResult": {"label": "//p:a"}}, "testResult": {}},
            {"id": {"testResult": {"label": "//p:b"}}, "testResult": {"executionInfo": {"cachedRemotely": True}}},
        ]
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / "bep.json"
            path.write_text("".join(json.dumps(event) + "\n" for event in events))
            self.assertEqual(compare.read_sources(path), {"//p:a": {"cached", "executed"}, "//p:b": {"cached"}})


if __name__ == "__main__":
    unittest.main()
