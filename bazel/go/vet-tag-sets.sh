#!/usr/bin/env bash
set -euo pipefail
vet=${1:?usage: vet-tag-sets.sh <vet label> <goos> <goarch> <set>...}
goos=${2:?goos} goarch=${3:?goarch}
shift 3
if [ "$goarch" = host ]; then
  goarch=$(go env GOARCH)
fi
actual=$(python3 "$(dirname "$0")/go_build_tags.py" . "$goos" "$goarch")
expected=$(printf -- '-tags=%s\n' "$@")
if [ "$actual" != "$expected" ]; then
  {
    echo "vet-tag-sets: $vet vets $goos/$goarch under these tag sets:"
    printf '  "%s",\n' "$@"
    echo "but go_build_tags.py derives these from the module's build constraints now:"
    printf '%s\n' "$actual" | sed 's/^-tags=//; s/.*/  "&",/'
    echo "Declare any missing Gazelle build tags in the BUILD.bazel files of the packages that use them,"
    echo "and run \`bazel run //:gazelle\` so the files behind it are declared by their Go targets;"
    echo "the vet's sets are read off those declarations, and a tag whose file needs it off is declared"
    echo "in that package too, as \`# legion:vet_tags_off <tag>\` (bazel/go/vet_tag_sets.bzl)."
    echo "Where the sets above cannot be reached that way, such as a file that needs one tag on and"
    echo "another off, vet_tag_sets has no form for them yet: say so on the change that needs it."
  } >&2
  exit 1
fi
echo "vet-tag-sets: $vet vets $goos/$goarch under each of the $(printf '%s\n' "$actual" | wc -l) tag sets go_build_tags.py derives"
