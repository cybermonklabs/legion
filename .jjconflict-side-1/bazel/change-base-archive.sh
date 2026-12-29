#!/usr/bin/env bash
set -euo pipefail

[ "$#" = 1 ] && [ -d "$1" ] || { echo "usage: change-base-archive.sh <repository directory>" >&2; exit 2; }
out=$(cd "$1" && pwd)
mkdir -p "$out/files"
(
  cd "$out/files"
  find . -type f -print0 | LC_ALL=C sort -z |
    LC_ALL=C TAR_OPTIONS='' tar --null --no-recursion -T - --format=gnu --mtime=@0 --owner=0 \
      --group=0 --numeric-owner --mode=0644 -cf "$out/files.tar"
)
rm -rf -- "$out/files"
