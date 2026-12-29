"""Names the Go files with a test that no build with testhooks compiles.

Usage: testhooks_off.py < <paths, one a line>. Bazel builds each Go test of a package that
//packages/envoy:test_tags.bzl names with testhooks, so a test whose build line refuses that tag,
under any choice of the line's other names, runs in no target. It prints the path of each.
"""

import itertools
import re
import sys
from pathlib import Path

from vet_tag_matrix import _names, constraint, evaluate

TAG = "testhooks"
TEST = re.compile(r"^func (Test|Benchmark|Example|Fuzz)", re.M)


def takes_the_tag(path: str) -> bool:
    """envoy_test_tags of //packages/envoy:test_tags.bzl, for a file of the repository."""
    return path.startswith("packages/envoy/") and not path.startswith("packages/envoy/infra/")


def _free(tree, names: dict):
    """tree with each name but TAG as a plain tag, so that evaluate leaves it to the choice: a race
    build or another platform can leave the test out too."""
    if tree[0] == "const":
        return tree
    if tree[0] == "name":
        return ("name", tree[1] if tree[1] == TAG else names[tree[1]])
    return (tree[0], *(_free(part, names) for part in tree[1:]))


def left_out(path: Path) -> bool:
    tree = constraint(path)
    found = set(_names(tree))
    if TAG not in found or not TEST.search(path.read_text(encoding="utf-8")):
        return False
    names = {name: f"free{at}" for at, name in enumerate(sorted(found - {TAG}))}
    free = _free(tree, names)
    for size in range(len(names) + 1):
        for chosen in map(set, itertools.combinations(names.values(), size)):
            without, given = (evaluate(free, on, "linux", "amd64", 1) for on in (chosen, chosen | {TAG}))
            if without and not given:
                return True
    return False


if __name__ == "__main__":
    for name in sys.stdin.read().splitlines():
        if takes_the_tag(name) and left_out(Path(name)):
            print(name)
