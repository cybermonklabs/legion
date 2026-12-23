#!/usr/bin/env bash
# change-base-archive.sh <out>: for a change_base repository with archive = True
# (bazel/change_base.bzl), writes <out>/files.tar of the files change-base.sh wrote below
# <out>/files, and removes <out>/files. A directory of the base that holds a BUILD file would be a
# package of its own below files/, whose files the repository's glob does not take; one tar holds
# them all.
#
# The tar is canonical: its entries are the files alone, no directory, at their paths below files/
# (./<path>), sorted by byte, each of mode 0644, time 0 and owner and group 0, in GNU format, so
# its bytes are a function of the files' paths and bytes alone and not of the umask, the clock or
# the order the files were written in. A base that holds none of the paths gives a tar of no
# entries.
#
# Exit codes: 0 done, 1 a step that failed, 2 a usage error.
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
