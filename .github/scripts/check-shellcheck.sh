#!/usr/bin/env bash
# ShellCheck at error severity over each `shell`-class file (the root .gitattributes' quality-class)
# that the change adds or edits: `git diff --no-renames --diff-filter=d` from the base commit to
# HEAD, through the pathspec `:(attr:quality-class=shell)`. When the change edits .gitattributes,
# this file or the shellcheck rows of .github/ci-tools.yaml, it reads every `shell`-class file
# instead, because a reclassified file or another ShellCheck then reaches files the diff does
# not list. `--norc`, no `-x`, and `unset SHELLCHECK_OPTS` make the result for each file depend on
# that file alone, so once main holds no error, the changed files are the whole set that can hold a
# new one. When the class lists no tracked file it fails UNKNOWN with exit 2: an edit of
# .gitattributes that leaves the class empty would leave this nothing to read and a pass.
# (.github/ci-notes/ci.md#the-census-of-file-classes-and-the-shellcheck-error-gate)
#
# The base is the commit the run is measured against, CI_BASE_SHA
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against), which
# //.github/scripts:shellcheck_check passes. Where the checkout lacks it (a checkout one commit
# deep), it is fetched from origin, one commit deep and without blobs: the diff of two trees needs
# no blob.
#
# One ShellCheck process per file: one process holds the memory of every file it read, and the
# largest shell files take gigabytes alone. So a file of 400 KiB or more runs alone, one after
# another. The rest run from a per-file queue, starting the next file as soon as a slot is free,
# with as many files at once as the available memory holds in 4 GiB parts, at least one and no
# more than the CPUs. A file with a finding prints it in gcc form.
#
# It exits with the highest status any ShellCheck process returned: 0, 1 for findings, and 2 to 4
# for ShellCheck's own errors (2 for a file it cannot read), naming the file of each status above
# 1. A file whose status went unrecorded counts as 2, named.
#
# Usage: .github/scripts/check-shellcheck.sh <base commit>
# ShellCheck is the one first on PATH (the target holds the pinned one, bazel/tools/defs.bzl).
set -euo pipefail

base=${1:?usage: check-shellcheck.sh <base commit>}
cd "$(dirname "$0")/../.."
# --norc keeps a .shellcheckrc from changing what is read; SHELLCHECK_OPTS would do the same from
# the environment, so a contributor's run reads what CI's reads.
unset SHELLCHECK_OPTS

if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  git fetch --no-tags --depth=1 --filter=blob:none origin "$base"
fi
[ -n "$(git ls-files ':(attr:quality-class=shell)')" ] ||
  { echo "::error file=.gitattributes::UNKNOWN: the shell class lists no tracked file, so ShellCheck would read nothing" >&2; exit 2; }

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
scope=(diff -z --name-only --no-renames --diff-filter=d "$base" HEAD)
if [ -n "$(git diff --name-only "$base" HEAD -- .gitattributes .github/scripts/check-shellcheck.sh)" ]; then
  scope=(ls-files -z)
elif [ -n "$(git diff --name-only "$base" HEAD -- .github/ci-tools.yaml)" ]; then
  # Only the ShellCheck rows change which executable reads the selected files. An unreadable
  # manifest or an empty selection cannot establish that the executable stayed the same.
  base_manifest="$scratch/base-ci-tools.yaml"
  rows_unchanged=false
  if git show "$base:.github/ci-tools.yaml" > "$base_manifest"; then
    if [ -n "${BAZEL_PINS:-}" ]; then
      if "$BAZEL_PINS" rows-changed --base "$base_manifest" --head .github/ci-tools.yaml --prefix shellcheck; then
        rows_unchanged=true
      fi
    elif command -v go >/dev/null 2>&1; then
      if GOWORK=off go run -C tools ./bazelci/cmd/bazel-pins rows-changed --base "$base_manifest" --head "$PWD/.github/ci-tools.yaml" --prefix shellcheck; then
        rows_unchanged=true
      fi
    fi
  fi
  if [ "$rows_unchanged" != true ]; then
    scope=(ls-files -z)
  fi
fi
git "${scope[@]}" -- ':(attr:quality-class=shell)' > "$scratch/shell-files"
count=$(($(tr -cd '\0' < "$scratch/shell-files" | wc -c)))
echo "ShellCheck $(shellcheck --version | sed -n 's/^version: //p') reads $count shell-class files"
if [ "$count" -eq 0 ]; then
  exit 0
fi

# Assign each file a 1-based slot so each process writes ShellCheck's exact status to its own
# status file instead of letting xargs collapse distinct error codes into 123.
: > "$scratch/alone"
: > "$scratch/together"
i=0
while IFS= read -r -d '' file; do
  i=$((i + 1))
  # A vanished or unreadable file still reaches ShellCheck, whose own read error is recorded.
  size=$(wc -c < "$file") || size=0
  if [ "$size" -ge 409600 ]; then
    printf '%s\0%s\0' "$i" "$file" >> "$scratch/alone"
  else
    printf '%s\0%s\0' "$i" "$file" >> "$scratch/together"
  fi
done < "$scratch/shell-files"
read -r jobs < <(awk '/^MemAvailable:/ { j = int($2 / 4194304); print (j < 1 ? 1 : j) }' /proc/meminfo)
jobs=$((jobs > $(nproc) ? $(nproc) : jobs))

mkdir "$scratch/status"
# shellcheck disable=SC2016 # the shell xargs starts expands these, once for each file
runner='shellcheck --norc --severity=error --format=gcc -- "$2"; echo "$?" > "$STATUS_DIR/$1"'
STATUS_DIR="$scratch/status" xargs -0 -r -n 2 -a "$scratch/alone" sh -c "$runner" sh ||
  echo "check-shellcheck: xargs exited $? on large files; each file whose status it left unrecorded is named below" >&2
STATUS_DIR="$scratch/status" xargs -0 -r -n 2 -P "$jobs" -a "$scratch/together" sh -c "$runner" sh ||
  echo "check-shellcheck: xargs exited $?; each file whose status it left unrecorded is named below" >&2

highest=0
i=0
while IFS= read -r -d '' file; do
  i=$((i + 1))
  status=""
  if [ -s "$scratch/status/$i" ]; then
    read -r status < "$scratch/status/$i"
  fi
  if [ -z "$status" ]; then
    echo "::error file=$file::no ShellCheck status was recorded for $file, which counts as 2" >&2
    status=2
  elif [ "$status" -gt 1 ]; then
    echo "::error file=$file::ShellCheck exited $status on this file" >&2
  fi
  [ "$status" -le "$highest" ] || highest=$status
done < "$scratch/shell-files"
echo "check-shellcheck: ShellCheck read $count file(s), and the highest status it exited with is $highest"
exit "$highest"
