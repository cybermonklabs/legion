"""Tests for .github/scripts/disk-cache-prune.py.

Each case builds a small disk cache of hand-serialised remote execution protos,
runs the script, and reads what is left.

A digest of size zero names no blob: Bazel never writes one (CombinedCache's
uploadFile returns at getSizeBytes() == 0) and never looks for one
(DiskCacheClient.checkDigestExists). The cases below hold the script to that,
because a cache Bazel wrote is almost all such digests and the cases that use
only non-empty ones cannot see the difference.
"""
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
PRUNE = ROOT / ".github/scripts/disk-cache-prune.py"
# The SHA-256 of no bytes, which every action with no stdout and no stderr names.
EMPTY_SHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"


def varint(value):
    out = bytearray()
    while True:
        byte = value & 0x7F
        value >>= 7
        out.append(byte | (0x80 if value else 0))
        if not value:
            return bytes(out)


def tag(number, wire):
    return varint(number << 3 | wire)


def delimited(number, payload):
    return tag(number, 2) + varint(len(payload)) + payload


def digest(name, size):
    return delimited(1, name.encode()) + tag(2, 0) + varint(size)


def output_file(path, name, size):
    return delimited(1, path.encode()) + delimited(2, digest(name, size))


def action_result(outputs):
    return b"".join(delimited(2, output_file(path, name, size)) for path, name, size in outputs)


def action_result_with_tree(tree_name, tree_size):
    return delimited(3, delimited(1, b"out") + delimited(3, digest(tree_name, tree_size)))


def tree(file_names):
    directory = b"".join(
        delimited(1, delimited(1, name.encode()) + delimited(2, digest(name, 1)))
        for name in file_names
    )
    return delimited(1, directory)


class PruneTest(unittest.TestCase):
    def setUp(self):
        self.work = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.cache = self.work / "disk"
        (self.cache / "ac").mkdir(parents=True)
        (self.cache / "cas").mkdir(parents=True)

    def blob(self, name, size):
        path = self.cache / "cas" / name[:2] / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(b"x" * size)
        return name

    def result(self, name, body):
        path = self.cache / "ac" / name[:2] / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(body)
        return name

    def run_prune(self, target):
        return subprocess.run(
            [sys.executable, "-I", str(PRUNE), str(self.cache), str(target)],
            capture_output=True, text=True, check=False)

    def names(self, kind):
        root = self.cache / kind
        return {path.name for path in root.rglob("*") if path.is_file()}

    def test_it_keeps_the_small_results_and_drops_the_large_one(self):
        self.blob("aa" * 32, 10)
        self.blob("bb" * 32, 10)
        self.blob("cc" * 32, 5000)
        small_one = self.result("11" * 32, action_result([("a", "aa" * 32, 10)]))
        small_two = self.result("22" * 32, action_result([("b", "bb" * 32, 10)]))
        big = self.result("33" * 32, action_result([("c", "cc" * 32, 5000)]))
        ran = self.run_prune(100)
        self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
        self.assertEqual(self.names("ac"), {small_one, small_two})
        self.assertNotIn(big, self.names("ac"))
        self.assertEqual(self.names("cas"), {"aa" * 32, "bb" * 32})

    def test_it_drops_a_result_that_already_names_a_blob_the_cache_does_not_hold(self):
        self.blob("aa" * 32, 10)
        kept = self.result("11" * 32, action_result([("a", "aa" * 32, 10)]))
        self.result("22" * 32, action_result([("b", "bb" * 32, 10)]))
        ran = self.run_prune(10_000)
        self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
        self.assertEqual(self.names("ac"), {kept})
        self.assertIn("1 already naming a blob the cache does not hold", ran.stdout)

    def test_it_keeps_a_result_whose_tree_names_blobs_and_keeps_those_blobs(self):
        leaves = ["a" * 64, "b" * 64]
        body = tree(leaves)
        tree_name = "dd" * 32
        self.blob(tree_name, len(body))
        (self.cache / "cas" / tree_name[:2] / tree_name).write_bytes(body)
        for leaf in leaves:
            self.blob(leaf, 1)
        kept = self.result("11" * 32, action_result_with_tree(tree_name, len(body)))
        ran = self.run_prune(10_000)
        self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
        self.assertEqual(self.names("ac"), {kept})
        self.assertEqual(self.names("cas"), {tree_name, *leaves})

    def test_a_tree_whose_leaf_is_missing_makes_the_result_unusable(self):
        leaves = ["a" * 64, "b" * 64]
        body = tree(leaves)
        tree_name = "dd" * 32
        path = self.cache / "cas" / tree_name[:2] / tree_name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(body)
        self.blob(leaves[0], 1)
        self.result("11" * 32, action_result_with_tree(tree_name, len(body)))
        ran = self.run_prune(10_000)
        self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
        self.assertEqual(self.names("ac"), set())

    def test_an_empty_action_cache_is_unknown_and_changes_nothing(self):
        kept = self.blob("aa" * 32, 10)
        ran = self.run_prune(1)
        self.assertEqual(ran.returncode, 1, ran.stdout + ran.stderr)
        self.assertIn("UNKNOWN", ran.stdout)
        self.assertEqual(self.names("cas"), {kept})

    def test_a_directory_that_is_not_a_cache_is_unknown(self):
        ran = subprocess.run(
            [sys.executable, "-I", str(PRUNE), str(self.work / "nothing"), "1"],
            capture_output=True, text=True, check=False)
        self.assertEqual(ran.returncode, 1, ran.stdout + ran.stderr)
        self.assertIn("UNKNOWN", ran.stdout)

    def test_a_target_of_zero_keeps_no_result(self):
        self.blob("aa" * 32, 10)
        self.result("11" * 32, action_result([("a", "aa" * 32, 10)]))
        ran = self.run_prune(0)
        self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
        self.assertEqual(self.names("ac"), set())
        self.assertEqual(self.names("cas"), set())

    def test_an_empty_stderr_digest_does_not_condemn_the_result(self):
        # Bazel sets stderr_digest whenever the file exists, empty or not
        # (UploadManifest.setStdoutStderr), and writes no blob for it. Reading that
        # as a blob the cache does not hold cut 8,281 of 8,282 results on run
        # 52509505230 and left 5,359,933 bytes of an 11.71 GB cache.
        kept_blob = self.blob("aa" * 32, 10)
        kept = self.result(
            "11" * 32,
            action_result([("a", "aa" * 32, 10)]) + delimited(8, digest(EMPTY_SHA256, 0)))
        ran = self.run_prune(100)
        self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
        self.assertEqual(self.names("ac"), {kept})
        self.assertEqual(self.names("cas"), {kept_blob})

    def test_an_empty_output_file_digest_does_not_condemn_the_result(self):
        kept_blob = self.blob("aa" * 32, 10)
        kept = self.result(
            "11" * 32, action_result([("a", "aa" * 32, 10), ("empty", EMPTY_SHA256, 0)]))
        ran = self.run_prune(100)
        self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
        self.assertEqual(self.names("ac"), {kept})
        self.assertEqual(self.names("cas"), {kept_blob})

    def test_a_missing_blob_of_real_size_still_condemns_the_result(self):
        # The control for the two cases above: the rule they relax must still bite.
        self.result("11" * 32, action_result([("a", "aa" * 32, 10)]))
        ran = self.run_prune(100)
        self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
        self.assertEqual(self.names("ac"), set())


if __name__ == "__main__":
    unittest.main()
