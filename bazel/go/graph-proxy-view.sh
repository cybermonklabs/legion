#!/usr/bin/env bash
set -euo pipefail

# Both proxy trees are Bazel runfiles. Only the paths that graph mode saw belong in the view.
graph=$1
workspace=$2
view=$3
mkdir -p -- "$view"
link_file() {
  local source=$1 path=$2
  mkdir -p -- "$view/${path%/*}"
  ln -s -- "$source" "$view/$path"
}

# Create our own writable directories; Bazel output directories can be read-only.
find -L "$graph/modules" -type f -print0 | while IFS= read -r -d '' file; do
  link_file "$file" "${file#"$graph/modules/"}"
done
while IFS= read -r -d '' path; do
  if [ ! -f "$workspace/$path" ]; then
    printf 'graph proxy: shared file %s is missing from the workspace proxy\n' "$path" >&2
    exit 1
  fi
  link_file "$workspace/$path" "$path"
done < "$graph/shared"
