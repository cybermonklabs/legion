"""Names the Go files with a test that testhooks takes out of a build.

Usage: testhooks_off.py < <paths, one a line>. Bazel builds each Go test of a package that
//packages/envoy:test_tags.bzl names with testhooks. So where a build line takes a test in without
that tag and leaves it out with it, for one choice of the line's other names, no target runs the test
in that build. It prints the path of each such file.
"""

import itertools
import re
import sys
from pathlib import Path

# The inventory runs under PYTHONSAFEPATH, which leaves this directory out.
sys.path.insert(0, str(Path(__file__).resolve().parent))
from vet_tag_matrix import constraint, names_of  # noqa: E402

TAG = "testhooks"
TEST = re.compile(r"^func (Test|Benchmark|Example|Fuzz)", re.M)


def takes_the_tag(path: str) -> bool:
    """envoy_test_tags of //packages/envoy:test_tags.bzl, for a file of the repository."""
    return path.startswith(("dispatch/", "packages/envoy/")) and not path.startswith("packages/envoy/infra/")


def _holds(tree, on: set) -> bool:
    """Whether a build with the names on takes the line in. Each name is free, race and the platforms
    too: a race build or another platform can lose the test as well."""
    kind, *parts = tree
    if kind == "const":
        return parts[0]
    if kind == "name":
        return parts[0] in on
    if kind == "not":
        return not _holds(parts[0], on)
    return (all if kind == "and" else any)(_holds(part, on) for part in parts)


def left_out(path: Path) -> bool:
    tree = constraint(path)
    others = set(names_of(tree))
    if TAG not in others or not TEST.search(path.read_text(encoding="utf-8")):
        return False
    others.remove(TAG)
    choices = itertools.chain.from_iterable(itertools.combinations(sorted(others), size) for size in range(len(others) + 1))
    return any(_holds(tree, set(on)) and not _holds(tree, {TAG, *on}) for on in choices)


if __name__ == "__main__":
    for name in sys.stdin.read().splitlines():
        if takes_the_tag(name) and left_out(Path(name)):
            print(name)
