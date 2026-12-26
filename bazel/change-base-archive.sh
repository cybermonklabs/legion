#!/usr/bin/env bash
set -euo pipefail

preserve_symlinks=false
if [ "${1:-}" = --preserve-symlinks ]; then
  preserve_symlinks=true
  shift
fi
[ "$#" = 1 ] && [ -d "$1" ] || { echo "usage: change-base-archive.sh [--preserve-symlinks] <repository directory>" >&2; exit 2; }
out=$(cd "$1" && pwd)
mkdir -p "$out/files"
(
  cd "$out/files"
  archive_mode=(--mode=0644)
  types=(-type f)
  if "$preserve_symlinks"; then
    invalid=$(find . \( \( ! -type d ! -type f ! -type l \) -o \( -type f -links +1 \) \) -print)
    if [ -n "$invalid" ]; then
      echo "change-base-archive.sh: unsupported source entry or hard link: $invalid" >&2
      exit 1
    fi
    archive_mode=()
    types=(\( -type f -o -type l \))
  fi
  find . "${types[@]}" -print0 | LC_ALL=C sort -z |
    LC_ALL=C TAR_OPTIONS='' tar --null --no-recursion -T - --format=gnu --mtime=@0 --owner=0 \
      --group=0 --numeric-owner ${archive_mode[@]+"${archive_mode[@]}"} -cf "$out/files.tar"
)
rm -rf -- "$out/files"
