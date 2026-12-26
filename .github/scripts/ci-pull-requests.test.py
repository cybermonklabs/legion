#!/usr/bin/env python3
import importlib.util
import subprocess
import tempfile
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location("ci_pull_requests", Path(__file__).with_name("ci-pull-requests.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


class PullRequests(unittest.TestCase):
    def test_head_and_first_parent_range(self):
        with tempfile.TemporaryDirectory() as directory:
            def git(*args):
                return subprocess.check_output(["git", "-C", directory, *args], text=True).strip()
            git("init", "-q")
            git("-c", "user.name=fixture", "-c", "user.email=fixture@example.com", "commit", "-q", "--allow-empty", "-m", "base (#5)")
            base = git("rev-parse", "HEAD")
            for subject in [
                "merge group: #13 at " + "a" * 40,
                "ordinary commit",
                "change (#9)",
                "another (#12)",
            ]:
                git("-c", "user.name=fixture", "-c", "user.email=fixture@example.com", "commit", "-q", "--allow-empty", "-m", subject)
            self.assertEqual(module.numbers(base, "HEAD", "", directory), [9, 12, 13])
            self.assertEqual(module.numbers(base, "HEAD", "7", directory), [7])
            with self.assertRaises(ValueError):
                module.numbers(base, "HEAD", "7\n8", directory)


if __name__ == "__main__":
    unittest.main()
