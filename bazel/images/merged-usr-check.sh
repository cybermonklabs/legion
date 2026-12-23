#!/usr/bin/env bash
# The test debian_layers (bazel/images/debian.bzl) makes for each of its calls: no layer it returns
# holds a top-level <top> or a member under one, which on the base's merged /usr would replace that
# symlink with a directory.
#
# Usage: merged-usr-check.sh <bsdtar> <tops> <layer.tar>...   (<tops> space-separated)
set -euo pipefail
tar=$1
read -r -a tops <<<"$2"
shift 2
pattern="^(\./)?($(IFS='|' && echo "${tops[*]}"))(/|$)"
status=0
for layer in "$@"; do
  listing=$("$tar" -tf "$layer")
  found=$(printf '%s\n' "$listing" | grep -E "$pattern" || true)
  if [ -n "$found" ]; then
    echo "merged-usr-check.sh: $layer holds members outside the base's merged /usr:" >&2
    printf '%s\n' "$found" | head -20 >&2
    status=1
  fi
done
exit "$status"
