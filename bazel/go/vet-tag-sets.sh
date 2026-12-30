#!/usr/bin/env bash
# Check that a vet's build-tag sets build every file of its module that any choice of the module's
# tags builds, and that they name no tag the module's build constraints do not.
# The sets come from bazel/go/vet_tags_repository.bzl, which reads the packages' declared tags and
# the files' constraints as text; go_build_tags.py reads them again with `go list`, which decides.
set -euo pipefail
vet=${1:?usage: vet-tag-sets.sh <vet label> <goos> <goarch> <set>...}
goos=${2:?goos} goarch=${3:?goarch}
shift 3
if [ "$goarch" = host ]; then
  goarch=$(go env GOARCH)
fi
if ! python3 "$(dirname "$0")/go_build_tags.py" . "$goos" "$goarch" --covers "$@"; then
  {
    echo "vet-tag-sets: $vet vets $goos/$goarch under these tag sets:"
    printf '  "%s",\n' "$@"
    echo "A file above that no set builds is a file this vet never reads. Declare the tags its"
    echo "package's Go files are built under in that package's BUILD.bazel, as"
    echo "\`# gazelle:build_tags <tag>\`, and run \`bazel run //:gazelle\`; the sets follow from"
    echo "those declarations and the files' own build constraints (bazel/go/vet_tag_matrix.py)."
    echo "A set that still misses a file is a fault of that reading: say so on the change."
  } >&2
  exit 1
fi
echo "vet-tag-sets: $vet vets $goos/$goarch under $# tag sets of the module's own declarations"
