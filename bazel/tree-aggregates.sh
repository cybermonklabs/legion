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
# - `go_tree`, for each directory GO_TREES names: a filegroup of the go_files of every Bazel
#   package under that directory outside a Go module of its own below it (a directory with a
#   go.mod, which go's ./... from the directory does not reach), its own among them, and of the
#   `go_tree_srcs` beside it. A package's go_files (bazel/go/defs.bzl) are its non-test Go files,
#   whatever their build constraint, by a glob, since a go_library's srcs leave out each file whose
#   constraint Gazelle reads as false. go_tree_srcs is a go_srcs (bazel/go/srcs.bzl) over every
#   go_library under that directory outside a Go module of its own below it, a main package's by
#   its go_binary (Gazelle makes a main package's go_library private to its own package, and the
#   binary embeds it), as `bazel query` lists them, sorted: it holds what the globs miss, the files
#   those packages embed and the sources of every package of this repository they import. A step
#   that type-checks or walks the directory's packages reads these files.
# A package added under such a directory is missing from its lists until this script runs again,
# and .github/scripts/ci-bazel-jobs.test.sh's tree-aggregates-complete case fails until it does.
#
# Usage: bazel/tree-aggregates.sh           writes each tree's, context_tree's, go_tree's and
#                                           go_tree_srcs' list into its BUILD.bazel
#        bazel/tree-aggregates.sh --check   writes nothing, and fails naming each tree or
#                                           context_tree whose list is not the packages under it,
#                                           and each go_tree or go_tree_srcs whose list is not the
#                                           packages, or the Go packages, under it outside a Go
#                                           module of its own below it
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
# lint's boundary step, whose dispatch-modules check reads every non-test Go file of the
# packages/envoy module, whatever its build constraint, and whose golangci-lint loads the packages
# of internal/dispatch/tables/lint-packages.txt and every package they import
# (//.github/scripts:dispatch_envoy_boundary).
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
  echo "::error::bazel query of the Go packages under ${GO_TREES[*]} failed, so each go_tree_srcs' list is unknown:" >&2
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
    "# The non-test Go files of every package under this directory outside a Go module of its own\n"
    "# below it, whatever their build constraints, and go_tree_srcs, for the steps that read or\n"
    "# type-check the directory's packages: bazel/tree-aggregates.sh writes the list, and the\n"
    "# tree-aggregates-complete case of .github/scripts/ci-bazel-jobs.test.sh holds it to the packages\n"
    "# under this directory outside a Go module of its own below it.\n"
    "# keep\n"
)
GO_SRCS_HEADER = (
    "# What go_tree's globs miss: the files the Go packages under this directory outside a Go module\n"
    "# of its own below it embed, and the sources of every package of this repository they import.\n"
    "# bazel/tree-aggregates.sh writes the list, and the tree-aggregates-complete case of\n"
    "# .github/scripts/ci-bazel-jobs.test.sh holds it to the go_library targets under this directory\n"
    "# outside a Go module of its own below it.\n"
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


def tree_labels(tree, files="all_files", names=None):
    """The all_files, or the files named, of every package under tree, or of each package names
    lists."""
    return [f":{files}" if p == tree else f"//{p}:{files}" for p in under(tree, packages if names is None else names)]


def block(labels, header=HEADER, name="tree"):
    return (header + f'filegroup(\n    name = "{name}",\n    srcs = [\n' + items(labels) + "    ],\n"
            '    visibility = ["//visibility:public"],\n)\n')


def nested(directory, package):
    """Whether package, at or under directory, is in a Go module of its own below directory: a
    directory on the way down from directory to package, or package itself, holds a go.mod.
    directory itself is never nested, whatever go.mod it holds."""
    base = Path(directory)
    for part in Path(package).relative_to(directory).parts:
        base /= part
        if (base / "go.mod").is_file():
            return True
    return False


def module_packages(directory):
    """Every package under directory outside a Go module of its own below it."""
    return [p for p in under(directory, packages) if not nested(directory, p)]


def go_srcs_labels(directory, names):
    """The go_library of each Go package names lists, a main package's go_binary in place of its
    library."""
    labels = []
    for package in names:
        if package not in go_targets:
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


def go_srcs_block(labels):
    return (GO_SRCS_HEADER + 'go_srcs(\n    name = "go_tree_srcs",\n'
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
        where = directory or "the repository"
        # Each block of the kind: (rule, name, labels, the block as written, what the labels are).
        if kind == "tree":
            labels = tree_labels(directory)
            blocks = [("filegroup", kind, labels, block(labels), f"the all_files of every package under {where}")]
        elif kind == "context_tree":
            labels = tree_labels(directory, "context_files")
            blocks = [("filegroup", kind, labels, block(labels, CONTEXT_HEADER, kind),
                       f"the context_files of every package under {where}")]
        else:
            outside = f"under {where} outside a Go module of its own below it"
            names = module_packages(directory)
            srcs, files = go_srcs_labels(directory, names), [":go_tree_srcs"] + tree_labels(directory, "go_files", names)
            blocks = [("go_srcs", "go_tree_srcs", srcs, go_srcs_block(srcs),
                       f"the go_library targets of every Go package {outside}"),
                      ("filegroup", kind, files, block(files, GO_HEADER, kind),
                       f"go_tree_srcs and the go_files of every package {outside}")]
        wanted = text
        for rule, name, _, new, _ in blocks:
            wanted = splice(wanted, new, rule, name)
        if kind == "go_tree":
            wanted = with_load(wanted)
        if wanted == text:
            continue
        if mode == "write":
            path.write_text(wanted)
            print("wrote " + " and ".join(f"//{directory}:{name}" for _, name, _, _, _ in blocks))
            continue
        for rule, name, labels, new, what in blocks:
            difference = differs(set(labels), held(text, rule, name))
            if difference is not None:
                print(f"::error file={path}:://{directory}:{name} is not {what} ({difference}): run bazel/tree-aggregates.sh")
            elif splice(text, new, rule, name) != text:
                print(f"::error file={path}:://{directory}:{name} holds {what}, "
                      f"but not in the form this script writes (its comment or its attributes): run bazel/tree-aggregates.sh")
        if kind == "go_tree" and with_load(text) != text:
            print(f"::error file={path}::{path} does not load go_srcs, the rule of //{directory}:go_tree_srcs: run bazel/tree-aggregates.sh")
        failed = True
sys.exit(1 if failed else 0)
PY
