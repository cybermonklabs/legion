#!/usr/bin/env bash
# The program of a go_vet's <name>_tag_sets (bazel/go/vet.bzl), run from the module's directory of
# its declared tree: the tag sets .github/scripts/go_build_tags.py derives from the module's files
# for a platform, which must be the vet's sets for that platform, in its order. Both sides keep the
# helper's -tags= spelling, so an empty set is a line of its own and cannot drop off the end.
#
# Usage: vet-tag-sets.sh <vet label> <goos> <goarch> <set>...   (each set comma-joined; a goarch
# of host is the architecture of the go on PATH, the leg's own)
set -euo pipefail
vet=${1:?usage: vet-tag-sets.sh <vet label> <goos> <goarch> <set>...}
goos=${2:?goos} goarch=${3:?goarch}
shift 3
if [ "$goarch" = host ]; then
  goarch=$(go env GOARCH)
fi
actual=$(python3 "$(dirname "$0")/../../.github/scripts/go_build_tags.py" . "$goos" "$goarch")
expected=$(printf -- '-tags=%s\n' "$@")
if [ "$actual" != "$expected" ]; then
  {
    echo "vet-tag-sets: $vet vets $goos/$goarch under these tag sets:"
    printf '  "%s",\n' "$@"
    echo "but go_build_tags.py derives these from the module's build constraints now:"
    printf '%s\n' "$actual" | sed 's/^-tags=//; s/.*/  "&",/'
    echo "First add each tag of these sets that the root BUILD.bazel's \`# gazelle:build_tags\` line lacks to that line,"
    echo "and run \`bazel run //:gazelle\` and bazel/tree-aggregates.sh, so the files behind it are in their targets' srcs;"
    echo "then write these as that variant's sets."
  } >&2
  exit 1
fi
echo "vet-tag-sets: $vet vets $goos/$goarch under each of the $(printf '%s\n' "$actual" | wc -l) tag sets go_build_tags.py derives"
