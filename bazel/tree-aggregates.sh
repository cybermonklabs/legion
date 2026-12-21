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
# - the `libraries` and `data` of each go_vet (bazel/go/vet.bzl) in the BUILD.bazel of a directory
#   VET_TREES names: the go_library targets of the Go packages its `scope` names, and the vet twin
#   of each go_test of those packages, where the go_vet lists data.
# A package added under such a directory is missing from its lists until this script runs again,
# and bazel/test-inventory.sh's tree-aggregates check fails until it does. Both modes also fail on
# a .go file under a VET_TREES directory, outside testdata, that no Go target there compiles: nogo
# vets only the files of some target, and Gazelle leaves out a file whose //go:build line needs a
# tag no `# gazelle:build_tags` line of its package or of a package above it declares
# (docs/testing/a-go-change-commits-the-build-files-gazelle-writes.md).
# bazel/tree_aggregates.py makes and checks the lists, from the answers of this script's queries.
#
# Usage: bazel/tree-aggregates.sh           writes each tree's, context_tree's, go_tree's and
#                                           go_tree_srcs' list and each go_vet's lists into its
#                                           BUILD.bazel
#        bazel/tree-aggregates.sh --check   writes nothing, and fails naming each tree or
#                                           context_tree whose list is not the packages under it,
#                                           each go_tree or go_tree_srcs whose list is not the
#                                           packages, or the Go packages, under it outside a Go
#                                           module of its own below it, each go_vet whose
#                                           lists are not the targets of its scope, and each .go
#                                           file no Go target under VET_TREES compiles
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

# The Go modules whose BUILD.bazel declares their go_vet targets (bazel/go/vet.bzl), each a Bazel
# package.
VET_TREES=(
  packages/daemon
  packages/envoy
  packages/envoy/infra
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

# The Go targets under the VET_TREES directories, but a go_binary with gotags of its own, which would
# build its whole closure again under those tags alone; and the go_library and go_binary targets
# each tree's BUILD.bazel may name: a main package's library is private to its package, and a
# go_binary that embeds it stands in.
vet_patterns=()
for dir in "${VET_TREES[@]}"; do
  vet_patterns+=("//$dir/...")
done
vet_set="set(${vet_patterns[*]})"
if ! "$bazel" query --output=label_kind \
  "kind(\"go_library|go_test|go_binary\", $vet_set) except attr(gotags, \"\\[.+\\]\", kind(go_binary, $vet_set))" \
  > "$scratch/vet-targets" 2> "$scratch/query.err"; then
  echo "::error::bazel query of the Go targets under ${VET_TREES[*]} failed, so each go_vet's lists are unknown:" >&2
  cat "$scratch/query.err" >&2
  exit 1
fi
: > "$scratch/vet-visible"
for dir in "${VET_TREES[@]}"; do
  if ! "$bazel" query --output=label "visible(//$dir:all_files, kind(\"go_library|go_binary\", //$dir/...))" \
    > "$scratch/visible" 2> "$scratch/query.err"; then
    echo "::error::bazel query of the Go targets //$dir sees failed, so its go_vet lists are unknown:" >&2
    cat "$scratch/query.err" >&2
    exit 1
  fi
  sed "s|^|$dir |" "$scratch/visible" >> "$scratch/vet-visible"
done
# Each go_binary under them with its attributes, for the library it embeds.
if ! "$bazel" query --output=streamed_jsonproto "kind(go_binary, $vet_set) except attr(gotags, \"\\[.+\\]\", kind(go_binary, $vet_set))" \
  > "$scratch/vet-binaries" 2> "$scratch/query.err"; then
  echo "::error::bazel query of the go_binary targets under ${VET_TREES[*]} failed, so which library each embeds is unknown:" >&2
  cat "$scratch/query.err" >&2
  exit 1
fi
# The go_test targets whose own build is a race or tagged one: a go_vet with twins =
# "race_or_tagged" holds their twins.
if ! "$bazel" query --output=label \
  "attr(race, \"^on$\", kind(go_test, $vet_set)) + attr(gotags, \"\\[.+\\]\", kind(go_test, $vet_set))" \
  > "$scratch/vet-race-or-tagged" 2> "$scratch/query.err"; then
  echo "::error::bazel query of the race and tagged Go tests under ${VET_TREES[*]} failed, so each go_vet's lists are unknown:" >&2
  cat "$scratch/query.err" >&2
  exit 1
fi
# The source files of the Go targets under them, in their srcs or in a filegroup there: a .go file
# of these modules outside them is one nothing compiles, so nogo vets nothing of it.
if ! "$bazel" query --output=label \
  "let go = kind(\"go_library|go_test|go_binary\", $vet_set) in kind(\"source file\", labels(srcs, \$go) + labels(srcs, kind(filegroup, labels(srcs, \$go))))" \
  > "$scratch/vet-sources" 2> "$scratch/query.err"; then
  echo "::error::bazel query of the sources of the Go targets under ${VET_TREES[*]} failed, so which .go file nothing vets is unknown:" >&2
  cat "$scratch/query.err" >&2
  exit 1
fi

python3 bazel/tree_aggregates.py "$mode" "$scratch/packages" "$scratch/go-targets" "$scratch/vet-targets" "$scratch/vet-visible" \
  "$scratch/vet-binaries" "$scratch/vet-race-or-tagged" "$scratch/vet-sources" \
  "${TREES[@]}" -- "${GO_TREES[@]}" -- "${CONTEXT_TREES[@]}" -- "${VET_TREES[@]}"
