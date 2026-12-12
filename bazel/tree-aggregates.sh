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
#   `go_tree_srcs` beside it. A package's go_files are its non-test Go files, by a glob
#   (bazel/go/defs.bzl says why). go_tree_srcs is a go_srcs (bazel/go/srcs.bzl) over every
#   go_library under that directory outside a Go module of its own below it, a main package's by
#   its go_binary (Gazelle makes a main package's go_library private to its own package, and the
#   binary embeds it), as `bazel query` lists them, sorted: it holds what the globs miss, the files
#   those packages embed and the sources of every package of this repository they import. A step
#   that type-checks or walks the directory's packages reads these files.
# - `go_test_tree`, for each directory GO_TREES names: a filegroup of the go_test_files of the
#   same packages as go_tree. cmd/listener's tests hold it beside go_tree: the host go they run
#   reads each .go file's package clause, imports and build constraints, test files included.
# A package added under such a directory is missing from its lists until this script runs again,
# and .github/scripts/ci-bazel-jobs.test.sh's tree-aggregates-complete case fails until it does.
# bazel/tree_aggregates.py makes and checks the lists, from the answers of this script's two
# queries.
#
# Usage: bazel/tree-aggregates.sh           writes each tree's, context_tree's, go_tree's,
#                                           go_tree_srcs' and go_test_tree's list into its BUILD.bazel
#        bazel/tree-aggregates.sh --check   writes nothing, and fails naming each tree or
#                                           context_tree whose list is not the packages under it,
#                                           and each go_tree, go_tree_srcs or go_test_tree whose
#                                           list is not the packages, or the Go packages, under it
#                                           outside a Go module of its own below it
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
  packages/envoy/internal/dispatch/api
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
# packages/envoy, for lint's boundary step (//.github/ci/jobs:lint_boundary_steps), the docs site's
# build (//docs/site:build), the tests of internal/dispatch/api, and the tests of cmd/listener
# (go_tree and go_test_tree).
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

python3 bazel/tree_aggregates.py "$mode" "$scratch/packages" "$scratch/go-targets" "${TREES[@]}" -- "${GO_TREES[@]}" -- "${CONTEXT_TREES[@]}"
