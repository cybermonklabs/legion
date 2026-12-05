#!/usr/bin/env bash
# Writes the `tree` filegroup of each directory TREES names: the all_files of every Bazel package
# under that directory, its own among them. A test that reads a whole tree (a source scan, a check
# over a module's files) holds the tree's aggregate in its data. A glob stops at a subpackage, so
# only a list of every package's all_files holds every file under a directory; a new package
# under it is missing from the list until this script runs again, and
# .github/scripts/ci-bazel-jobs.test.sh's tree-aggregates-complete case fails until it does.
#
# Usage: bazel/tree-aggregates.sh           writes each tree's list into its BUILD.bazel
#        bazel/tree-aggregates.sh --check   writes nothing, and fails naming each tree whose list
#                                           is not the packages under it
# BAZEL names the Bazel command to run (default: bazel).
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

bazel=${BAZEL:-bazel}
mode=write
case "${1:-}" in
  --check) mode=check ;;
  "") ;;
  *) echo "usage: bazel/tree-aggregates.sh [--check]" >&2; exit 2 ;;
esac

# The directories some test reads whole, "" being the repository; each is a Bazel package.
TREES=(
  ""
  .github/actions
  packages/cipher-client
  packages/claude-envoy
  packages/daemon
  packages/envoy
  packages/envoy-client
  packages/envoy/cmd
  packages/envoy/infra
  packages/envoy/internal/cipher/proxyrules
  packages/envoy/internal/cipher/secretstore
  packages/envoy/internal/dispatch
  packages/envoy/internal/dispatch/docs
  packages/envoy/internal/dispatch/store/storetest
  packages/envoy/internal/fold
  packages/envoy/modelreplay/fixturelock
  packages/pi-envoy
  packages/pi-legion
  packages/pi-shared
  packages/proof-editor
  patches
  scripts
  skills
  tests/models
  tools
)

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

if ! "$bazel" query --output=package //... > "$scratch/packages" 2> "$scratch/query.err"; then
  echo "::error::bazel query //... failed, so the packages under each tree are unknown:" >&2
  cat "$scratch/query.err" >&2
  exit 1
fi

python3 - "$mode" "$scratch/packages" "${TREES[@]}" <<'PY'
import sys
from pathlib import Path

mode, packages_file, trees = sys.argv[1], sys.argv[2], sys.argv[3:]
packages = sorted({line.strip() for line in Path(packages_file).read_text().splitlines() if not line.startswith("@")})

HEADER = (
    "# The all_files of every package under this directory, for the tests that read the whole tree:\n"
    "# bazel/tree-aggregates.sh writes the list, and the tree-aggregates-complete case of\n"
    "# .github/scripts/ci-bazel-jobs.test.sh holds it to the packages under this directory.\n"
    "# keep\n"
)


def order(label):
    """buildifier's order of a list of labels: this package's first, then by package and name."""
    package, _, name = label.partition(":")
    return (0 if label.startswith(":") else 1, package, name)


def block(tree):
    under = [p for p in packages if tree == "" or p == tree or p.startswith(tree + "/")]
    labels = sorted((":all_files" if p == tree else f"//{p}:all_files") for p in under)
    items = "".join(f'        "{label}",\n' for label in sorted(labels, key=order))
    return (HEADER + 'filegroup(\n    name = "tree",\n    srcs = [\n' + items + "    ],\n"
            '    visibility = ["//visibility:public"],\n)\n')


def splice(text, new):
    """text with its tree block (the comment lines above `filegroup(` named tree, through its
    closing parenthesis) replaced by new, or new appended when it has none."""
    lines = text.splitlines(keepends=True)
    for at in range(len(lines) - 1):
        if lines[at] == "filegroup(\n" and lines[at + 1] == '    name = "tree",\n':
            start = at
            while start > 0 and lines[start - 1].startswith("#"):
                start -= 1
            end = next(i for i in range(at, len(lines)) if lines[i] == ")\n") + 1
            return "".join(lines[:start]) + new + "".join(lines[end:])
    return text.rstrip("\n") + "\n\n" + new


failed = False
for tree in trees:
    if tree not in packages:
        print(f"::error::{tree or '//'} is no Bazel package, so it holds no tree: give it a BUILD.bazel, or take it out of TREES in bazel/tree-aggregates.sh")
        failed = True
        continue
    path = Path(tree, "BUILD.bazel") if tree else Path("BUILD.bazel")
    text = path.read_text()
    wanted = splice(text, block(tree))
    if wanted == text:
        continue
    if mode == "write":
        path.write_text(wanted)
        print(f"wrote //{tree}:tree")
    else:
        print(f"::error file={path}:://{tree}:tree is not the all_files of every package under {tree or 'the repository'}: run bazel/tree-aggregates.sh")
        failed = True
sys.exit(1 if failed else 0)
PY
