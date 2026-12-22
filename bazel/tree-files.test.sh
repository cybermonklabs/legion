#!/usr/bin/env bash
# tree_files keeps matching files, excludes a suffix, and keeps an explicit path.
set -euo pipefail

root=bazel/testdata/tree-files
for path in "$root/kept.keep" "$root/kept.script" "$root/explicit.skip.keep"; do
  [ -f "$path" ] || { echo "missing selected file: $path" >&2; exit 1; }
done
for path in "$root/excluded.skip.keep" "$root/unmatched.txt"; do
  [ ! -e "$path" ] || { echo "unexpected file: $path" >&2; exit 1; }
done
echo "PASS: selected, excluded and explicitly named files"
