#!/usr/bin/env bash
set -euo pipefail
tar=$1 archive=$2 output=$3
members=$(mktemp)
trap 'rm -f "$members"' EXIT

# A missing or empty package member is not a successful empty image layer.
"$tar" -tf "$archive" > "$members"
if [[ ! -s $members ]]; then
  echo "debian-tar: $archive contains no members" >&2
  exit 1
fi
"$tar" -cf "$output" "@$archive"
