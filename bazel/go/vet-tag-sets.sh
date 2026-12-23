#!/usr/bin/env bash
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
    echo "Declare any missing Gazelle build tags in the BUILD.bazel files of the packages that use them,"
    echo "and run \`bazel run //:gazelle\` so the files behind it are declared by their Go targets;"
    echo "then write these as that variant's sets."
  } >&2
  exit 1
fi
echo "vet-tag-sets: $vet vets $goos/$goarch under each of the $(printf '%s\n' "$actual" | wc -l) tag sets go_build_tags.py derives"
