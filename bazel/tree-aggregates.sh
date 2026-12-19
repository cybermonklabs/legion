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
#   that type-checks or walks the directory's packages reads these files. Beside them,
#   `go_all_tree` lists the go_all_files of the same packages, every Go file and no other, for a
#   step that reads only Go files (go_build_tags.py's), which no other file's change then reaches.
# - `go_vet_targets`, for each directory VET_TREES names: a testonly filegroup of every go_test, and
#   the go_library (a main package's go_binary named for its directory, which embeds its private
#   library), of every Bazel package under that directory outside a Go module of its own below it,
#   which the go_vet tests (bazel/go/vet.bzl) build under each tag set, so that rules_go's nogo vets
#   each package, its tests among them; and beside it, the part of it each VET_SUBSETS line names.
# A package added under such a directory is missing from its lists until this script runs again,
# and bazel/test-inventory.sh's tree-aggregates check fails until it does.
# bazel/tree_aggregates.py makes and checks the lists, from the answers of this script's two
# queries.
#
# Usage: bazel/tree-aggregates.sh           writes each tree's, context_tree's, go_tree's,
#                                           go_tree_srcs' and go_vet_targets' list into its
#                                           BUILD.bazel
#        bazel/tree-aggregates.sh --check   writes nothing, and fails naming each tree or
#                                           context_tree whose list is not the packages under it,
#                                           each go_tree or go_tree_srcs whose list is not the
#                                           packages, or the Go packages, under it outside a Go
#                                           module of its own below it, and each go_vet_targets
#                                           whose list is not their Go targets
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
# packages/envoy, for the boundary check (//.github/scripts:dispatch_boundary), the docs site's
# build (//docs/site:build), and the tests of internal/dispatch/api.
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

# The roots of the Go modules whose packages the go_vet tests vet whole, each a Bazel package: each
# holds `go_vet_targets`, which its go_vet tests (bazel/go/vet.bzl) build under each tag set. Each
# is in VET_VISIBILITY of bazel/go/vet.bzl, so the list can name every go_test under it.
VET_TREES=(
  packages/envoy
  packages/envoy/infra
)

# The parts of a VET_TREES module that a go_vet test builds under a tag set of its own, one a line:
# the VET_TREES directory whose BUILD.bazel holds the list, the list's name, and the packages it
# holds, each relative to that directory, a package or a directory/... for every package under it.
# go_vet_cipher_targets: what go vet -tags cipher_no_<kind> vetted, the cipher commands and the
# packages of the cipher service and its client.
VET_SUBSETS=(
  "packages/envoy go_vet_cipher_targets cmd/cipherd cmd/cipher cmd/cipher-helper internal/cipher/... internal/cipherclient/..."
)

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

if ! "$bazel" query --output=package //... > "$scratch/packages" 2> "$scratch/query.err"; then
  echo "::error::bazel query //... failed, so the packages under each tree are unknown:" >&2
  cat "$scratch/query.err" >&2
  exit 1
fi

patterns=()
for dir in "${GO_TREES[@]}" "${VET_TREES[@]}"; do
  patterns+=("//$dir/...")
done
# A go_test_part compiles its base test's sources again under a name of its own (bazel/go/defs.bzl),
# so the lists leave it out: its base test's archive holds the same files.
if ! "$bazel" query --output=label_kind "kind(\"go_library|go_binary|go_test\", set(${patterns[*]})) except attr(generator_function, \"^go_test_part\$\", set(${patterns[*]}))" \
  > "$scratch/go-targets" 2> "$scratch/query.err"; then
  echo "::error::bazel query of the Go packages under ${GO_TREES[*]} ${VET_TREES[*]} failed, so each go_tree_srcs' and go_vet_targets' list is unknown:" >&2
  cat "$scratch/query.err" >&2
  exit 1
fi

python3 bazel/tree_aggregates.py "$mode" "$scratch/packages" "$scratch/go-targets" "${TREES[@]}" -- "${GO_TREES[@]}" -- "${CONTEXT_TREES[@]}" -- "${VET_TREES[@]}" -- "${VET_SUBSETS[@]}"
