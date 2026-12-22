#!/usr/bin/env bash
# Write or check the libraries and test twins of each go_vet in VET_TREES.
# File tree aggregates are declared by each Bazel package; this script does not write them.
# Both modes report Go files below those modules that no Go target compiles and nogo cannot vet.
# Usage: bazel/tree-aggregates.sh [--check]
# BAZEL names the Bazel command (default: bazel).
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

bazel=${BAZEL:-bazel}
mode=write
case "${1:-}" in
  --check) mode=check ;;
  "") ;;
  *) echo "usage: bazel/tree-aggregates.sh [--check]" >&2; exit 2 ;;
esac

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
  echo "::error::bazel query //... failed, so the packages in each go_vet's scope are unknown:" >&2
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

python3 bazel/tree_aggregates.py "$mode" "$scratch/packages" "$scratch/vet-targets" "$scratch/vet-visible" \
  "$scratch/vet-binaries" "$scratch/vet-race-or-tagged" "$scratch/vet-sources" "${VET_TREES[@]}"
