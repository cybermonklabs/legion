"""The disk cache writer builds with ci.yaml's build flags.

A flag that differs between .github/workflows/ci.yaml and
.github/workflows/disk-cache.yaml changes every action key, so ci would read the
cache and hit nothing, and no step would fail. This test holds the two equal. It also holds the
writer to one part for the runner-bound shards of .github/scripts/main-cache-parts.py.
"""
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
CI = ROOT / ".github/workflows/ci.yaml"
WRITER = ROOT / ".github/workflows/disk-cache.yaml"
FLAGS = re.compile(r"^[ \t]*bazel_flags=\((.*?)\)\n", re.DOTALL | re.MULTILINE)


def flags(path):
    """The words of the one bazel_flags=( ... ) array in a workflow."""
    text = path.read_text()
    found = FLAGS.findall(text)
    if len(found) != 1:
        raise AssertionError(f"{path} holds {len(found)} bazel_flags arrays, not one")
    return tuple(found[0].split())


class DiskCacheFlagsTest(unittest.TestCase):
    def test_the_writer_builds_with_the_ci_build_flags(self):
        self.assertEqual(flags(WRITER), flags(CI))

    def test_the_flags_are_not_an_empty_list(self):
        # A regex that matched an empty array would make the test above pass on nothing.
        self.assertGreater(len(flags(CI)), 5)

    def test_a_changed_flag_is_refused(self):
        changed = list(flags(CI))
        changed[0] = "--config=other"
        self.assertNotEqual(tuple(changed), flags(WRITER))

    def test_the_writer_passes_the_disk_cache_and_ci_does_not_write_one(self):
        self.assertIn("--disk_cache=", WRITER.read_text())

    def test_the_writer_builds_the_runner_bound_shards_in_one_part(self):
        # main-cache-parts.py divide gives them up to 8 parts, each a build, a prune and a clean here.
        text = WRITER.read_text()
        self.assertIn('main-cache-parts.py" build-parts "$selection"', text)
        self.assertNotIn('main-cache-parts.py" divide', text)


if __name__ == "__main__":
    unittest.main()
