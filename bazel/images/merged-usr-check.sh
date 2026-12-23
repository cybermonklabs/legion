#!/usr/bin/env bash
# The test debian_layers (bazel/images/debian.bzl) makes for each of its calls: no layer it returns
# holds /bin, /sbin, /lib or /lib64 or a member under them, which on the base's merged /usr would
# replace that symlink with a directory.
#
# Usage: merged-usr-check.sh <bsdtar> <layer.tar>...
set -euo pipefail
tar=$1
shift
status=0
for layer in "$@"; do
  found=$("$tar" -tf "$layer" | grep -E '^(\./)?(bin|sbin|lib|lib64)(/|$)' || true)
  if [ -n "$found" ]; then
    echo "merged-usr-check.sh: $layer holds members outside the base's merged /usr:" >&2
    printf '%s\n' "$found" | head -20 >&2
    status=1
  fi
done
exit "$status"
