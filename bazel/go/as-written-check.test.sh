#!/usr/bin/env bash
# Every rule of this repository that reads the Go sources of its deps must read them as a person
# wrote them. The .bzl files come from the tree, so a new rule in a new package joins this check
# without being named anywhere.
set -euo pipefail
root=${TEST_SRCDIR:-.}/${TEST_WORKSPACE:-_main}
check=$root/bazel/go/as_written_check.py
mapfile -t files < <(find -L "$root" -name '*.bzl' -type f | sort)
if [ "${#files[@]}" -eq 0 ]; then
  echo "as-written-check: the runfiles hold no .bzl file, so nothing was checked" >&2
  exit 1
fi
echo "as-written-check: ${#files[@]} .bzl files"
python3 "$check" "${files[@]}"
