import importlib.util
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location("ci_cache_find", Path(__file__).with_name("ci-cache-find.py"))
find = importlib.util.module_from_spec(spec)
spec.loader.exec_module(find)


class CachedRunTest(unittest.TestCase):
    def test_keeps_only_successful_group_runs_of_the_same_tree_newest_first(self):
        rows = [
            {"id": 1, "event": "merge_group", "head_branch": "queue", "conclusion": "success", "created_at": "2026-01-01T01:00:00Z", "head_commit": {"tree_id": "tree"}},
            {"id": 2, "event": "workflow_dispatch", "head_branch": "force-march/group", "conclusion": "success", "created_at": "2026-01-01T02:00:00Z", "head_commit": {"tree_id": "tree"}},
            {"id": 3, "event": "workflow_dispatch", "head_branch": "main", "conclusion": "success", "created_at": "2026-01-01T03:00:00Z", "head_commit": {"tree_id": "tree"}},
            {"id": 4, "event": "merge_group", "head_branch": "queue", "conclusion": "failure", "created_at": "2026-01-01T04:00:00Z", "head_commit": {"tree_id": "tree"}},
            {"id": 5, "event": "merge_group", "head_branch": "queue", "conclusion": "success", "created_at": "2026-01-01T05:00:00Z", "head_commit": {"tree_id": "other"}},
        ]
        self.assertEqual([r["id"] for r in find.candidates(rows, "tree")], [2, 1])
        self.assertEqual(find.candidates(rows, "missing"), [])


if __name__ == "__main__":
    unittest.main()
