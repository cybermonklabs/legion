#!/usr/bin/env bash
# Writes the aggregates of whole directories, each into the BUILD.bazel of its directory:
# - `tree`, for each directory TREES names: a filegroup of the all_files of every Bazel package
#   under that directory, its own among them. A test that reads a whole tree (a source scan, a check
#   over a module's files) holds the tree's aggregate in its data. A glob stops at a subpackage, so
#   only a list of every package's all_files holds every file under a directory.
# - `context_tree`, for each directory CONTEXT_TREES names: a filegroup of the context_files of every
#   Bazel package under that directory (bazel/go/defs.bzl): every file but the Go test files and
#   the testdata the root .dockerignore drops. An image target whose build copies the directory
#   whole holds its context_tree in its data, so a change to those files alone reaches no image
#   target.
# - `go_tree`, for each directory GO_TREES names: a go_srcs (bazel/go/srcs.bzl) over every
#   go_library under that directory, a main package's by its go_binary (Gazelle makes a main
#   package's go_library private to its own package, and the binary embeds it), as `bazel query`
#   lists them, sorted, but those of a Go module of its own below the directory (a directory with
#   a go.mod, which go's ./... from the directory does not reach). Its files are the sources of
#   those packages and of every package of this repository they import, which a step that
#   type-checks or walks the directory's packages reads.
# A package added under such a directory is missing from its lists until this script runs again,
# and .github/scripts/ci-bazel-jobs.test.sh's tree-aggregates-complete case fails until it does.
#
# Usage: bazel/tree-aggregates.sh           writes each tree's, context_tree's and go_tree's list
#                                           into its BUILD.bazel
#        bazel/tree-aggregates.sh --check   writes nothing, and fails naming each tree or
#                                           context_tree whose list is not the packages under it,
#                                           and each go_tree whose list is not the Go packages
#                                           under it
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
  packages/envoy/cmd/dispatch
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

# The directories whose Go packages some step type-checks or walks whole, each a Bazel package:
# lint's boundary step, whose dispatch-modules check walks every package of the packages/envoy
# module and whose golangci-lint loads the packages of internal/dispatch/tables/lint-packages.txt
# and every package they import (//.github/scripts:dispatch_envoy_boundary).
GO_TREES=(
  packages/envoy
)

# The directories an image build copies whole whose packages hold files the root .dockerignore
# drops from its context (Go test files, testdata), each a Bazel package: the worker image's target
# (//packages/daemon:worker_image) holds each one's context_tree.
CONTEXT_TREES=(
  packages/daemon
  packages/envoy
  packages/pi-legion
)

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

if ! "$bazel" query --output=package //... > "$scratch/packages" 2> "$scratch/query.err"; then
  echo "::error::bazel query //... failed, so the packages under each tree are unknown:" >&2
  cat "$scratch/query.err" >&2
  exit 1
fi

patterns=()
for dir in "${GO_TREES[@]}"; do
  patterns+=("//$dir/...")
done
if ! "$bazel" query --output=label_kind "kind(\"go_library|go_binary\", set(${patterns[*]}))" \
  > "$scratch/go-targets" 2> "$scratch/query.err"; then
  echo "::error::bazel query of the Go packages under ${GO_TREES[*]} failed, so each go_tree's list is unknown:" >&2
  cat "$scratch/query.err" >&2
  exit 1
fi

python3 - "$mode" "$scratch/packages" "$scratch/go-targets" "${TREES[@]}" -- "${GO_TREES[@]}" -- "${CONTEXT_TREES[@]}" <<'PY'
import sys
from pathlib import Path

mode, packages_file, go_targets_file = sys.argv[1:4]
rest = sys.argv[4:]
split = rest.index("--")
trees, rest = rest[:split], rest[split + 1:]
split = rest.index("--")
go_trees, context_trees = rest[:split], rest[split + 1:]
packages = sorted({line.strip() for line in Path(packages_file).read_text().splitlines() if not line.startswith("@")})

# `<kind> rule //<package>:<name>` for each go_library and go_binary under a GO_TREES directory.
go_targets = {}
for line in Path(go_targets_file).read_text().splitlines():
    kind, _, label = line.split(" ")
    if kind in ("go_library", "go_binary"):
        package, _, name = label[2:].partition(":")
        go_targets.setdefault(package, {}).setdefault(kind, []).append(name)

HEADER = (
    "# The all_files of every package under this directory, for the tests that read the whole tree:\n"
    "# bazel/tree-aggregates.sh writes the list, and the tree-aggregates-complete case of\n"
    "# .github/scripts/ci-bazel-jobs.test.sh holds it to the packages under this directory.\n"
    "# keep\n"
)
CONTEXT_HEADER = (
    "# The context_files of every package under this directory, for the image targets whose builds copy\n"
    "# it whole: bazel/tree-aggregates.sh writes the list, and the tree-aggregates-complete case of\n"
    "# .github/scripts/ci-bazel-jobs.test.sh holds it to the packages under this directory.\n"
    "# keep\n"
)
GO_HEADER = (
    "# The sources of every Go package under this directory and of every package of this repository\n"
    "# they import, for the steps that type-check the directory's packages: bazel/tree-aggregates.sh\n"
    "# writes the list, and the tree-aggregates-complete case of .github/scripts/ci-bazel-jobs.test.sh\n"
    "# holds it to the go_library targets under this directory.\n"
    "# keep\n"
)
GO_SRCS_LOAD = 'load("//bazel/go:srcs.bzl", "go_srcs")  # keep\n'


def order(label):
    """buildifier's order of a list of labels: this package's first, then by package and name."""
    package, _, name = label.partition(":")
    return (0 if label.startswith(":") else 1, package, name)


def under(directory, names):
    return [p for p in names if directory == "" or p == directory or p.startswith(directory + "/")]


def items(labels):
    return "".join(f'        "{label}",\n' for label in sorted(labels, key=order))


def tree_labels(tree, files="all_files"):
    """The all_files, or the files named, of every package under tree."""
    return [f":{files}" if p == tree else f"//{p}:{files}" for p in under(tree, packages)]


def block(labels, header=HEADER, name="tree"):
    return (header + f'filegroup(\n    name = "{name}",\n    srcs = [\n' + items(labels) + "    ],\n"
            '    visibility = ["//visibility:public"],\n)\n')


def nested(directory, package):
    """Whether package, under directory, is in a Go module of its own below directory: a directory
    between them, or the package's own, holds a go.mod."""
    base = directory
    for part in package[len(directory):].strip("/").split("/"):
        base = f"{base}/{part}" if base else part
        if Path(base, "go.mod").is_file():
            return True
    return False


def go_labels(directory):
    """Every go_library under directory outside a Go module of its own below it, a main package's
    go_binary in place of its library."""
    labels = []
    for package in under(directory, sorted(go_targets)):
        if package != directory and nested(directory, package):
            continue
        kinds = go_targets[package]
        for name in sorted(kinds.get("go_binary") or kinds.get("go_library", [])):
            if package == directory:
                labels.append(f":{name}")
            elif package.rsplit("/", 1)[-1] == name:
                labels.append(f"//{package}")
            else:
                labels.append(f"//{package}:{name}")
    return labels


def go_block(labels):
    return (GO_HEADER + 'go_srcs(\n    name = "go_tree",\n    visibility = ["//visibility:public"],\n'
            "    deps = [\n" + items(labels) + "    ],\n)\n")


def find(lines, rule, name):
    """(start, end) of the block of rule named name, its comment lines above included, or None."""
    for at in range(len(lines) - 1):
        if lines[at] == f"{rule}(\n" and lines[at + 1] == f'    name = "{name}",\n':
            start = at
            while start > 0 and lines[start - 1].startswith("#"):
                start -= 1
            end = next(i for i in range(at, len(lines)) if lines[i] == ")\n") + 1
            return start, end
    return None


def held(text, rule, name):
    """The quoted labels the block of rule named name holds now, or an empty set without one."""
    lines = text.splitlines(keepends=True)
    found = find(lines, rule, name)
    if found is None:
        return set()
    return {line.strip().strip(",").strip('"') for line in lines[found[0]:found[1]] if line.startswith('        "')}


def splice(text, new, rule, name):
    """text with its block of rule named name replaced by new, or new appended when it has none."""
    lines = text.splitlines(keepends=True)
    found = find(lines, rule, name)
    if found is not None:
        return "".join(lines[:found[0]]) + new + "".join(lines[found[1]:])
    return text.rstrip("\n") + "\n\n" + new


def with_load(text):
    """text with go_srcs loaded: after its last load line, or first when it has none."""
    lines = text.splitlines(keepends=True)
    if any(line.startswith("load(") and '"go_srcs"' in line for line in lines):
        return text
    loads = [i for i, line in enumerate(lines) if line.startswith("load(")]
    at = loads[-1] + 1 if loads else 0
    return "".join(lines[:at]) + GO_SRCS_LOAD + ("" if loads else "\n") + "".join(lines[at:])


def differs(want, have):
    """What the list lacks and what it holds beyond want, or None when it holds exactly want."""
    lacks, extra = sorted(want - have, key=order), sorted(have - want, key=order)
    if not lacks and not extra:
        return None
    return "; ".join(([f"it lacks {', '.join(lacks)}"] if lacks else []) +
                     ([f"it holds {', '.join(extra)}, which is none of them"] if extra else []))


failed = False
for kind, names, directories in (("tree", "TREES", trees), ("context_tree", "CONTEXT_TREES", context_trees),
                                 ("go_tree", "GO_TREES", go_trees)):
    for directory in directories:
        if directory not in packages:
            print(f"::error::{directory or '//'} is no Bazel package, so it holds no {kind}: give it a BUILD.bazel, or take it out of {names} in bazel/tree-aggregates.sh")
            failed = True
            continue
        path = Path(directory, "BUILD.bazel") if directory else Path("BUILD.bazel")
        text = path.read_text()
        if kind == "tree":
            rule, labels = "filegroup", tree_labels(directory)
            wanted = splice(text, block(labels), rule, kind)
            what = "the all_files of every package"
        elif kind == "context_tree":
            rule, labels = "filegroup", tree_labels(directory, "context_files")
            wanted = splice(text, block(labels, CONTEXT_HEADER, kind), rule, kind)
            what = "the context_files of every package"
        else:
            rule, labels = "go_srcs", go_labels(directory)
            wanted = with_load(splice(text, go_block(labels), rule, kind))
            what = "the go_library targets of every Go package"
        if wanted == text:
            continue
        if mode == "write":
            path.write_text(wanted)
            print(f"wrote //{directory}:{kind}")
        else:
            difference = differs(set(labels), held(text, rule, kind))
            if difference is None:
                print(f"::error file={path}:://{directory}:{kind} holds {what} under {directory or 'the repository'}, "
                      f"but not in the form this script writes (its comment, its attributes or the load of its rule): run bazel/tree-aggregates.sh")
            else:
                print(f"::error file={path}:://{directory}:{kind} is not {what} under {directory or 'the repository'} "
                      f"({difference}): run bazel/tree-aggregates.sh")
            failed = True
sys.exit(1 if failed else 0)
PY
