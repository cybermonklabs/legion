#!/usr/bin/env bash
set -euo pipefail

[ "$#" -eq 4 ] || {
  echo "usage: release-install-tar.sh <bun> <finalizer> <tree> <tar>" >&2
  exit 2
}
bun=$1
finalizer=$2
tree=$3
tar=$4

"$bun" "$finalizer" "$tree" >&2
list=$(mktemp "${TMPDIR:-/tmp}/release-install-tar.XXXXXX")
trap 'rm -f -- "$list"' EXIT
(cd -- "$tree" && find . -name node_modules -type d -prune -print | LC_ALL=C sort) >"$list"
tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$tar" -C "$tree" -T "$list"
