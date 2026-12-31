#!/usr/bin/env bash
# untagged-sources.sh TAG NAME LISTING OUT: writes the empty file OUT when no Go file LISTING names,
# one path a line, has a build line that names TAG, in any form Go reads. NAME is the binary built
# without TAG.
set -euo pipefail
tag=$1 name=$2 listing=$3 out=$4
mapfile -t sources <"$listing"
if [ "${#sources[@]}" -eq 0 ]; then
  echo "$name: $listing names no Go file, so nothing was checked" >&2
  exit 2
fi
status=0
bom=$'\xEF\xBB\xBF'
named=$(grep -lE "^($bom)?[[:space:]]*//(go:build|[[:space:]]*[+]build)[[:space:]](.*[^[:alnum:]_.])?$tag([^[:alnum:]_.]|\$)" -- "${sources[@]}") || status=$?
case $status in
  0)
    echo "$name is built without the $tag tag, and these of its files name it:" >&2
    mapfile -t files <<<"$named"
    printf '  %s\n' "${files[@]}" >&2
    echo "Build it with go_tagged_inner (bazel/go/defs.bzl) and list it in binaries, not untagged_binaries." >&2
    exit 1
    ;;
  1) : >"$out" ;;
  *) exit "$status" ;;
esac

# INFRA-6469 one-job stress: do not merge.
