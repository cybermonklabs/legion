#!/usr/bin/env bash
# ShellCheck at error severity over every shell-class file a change adds or edits, run by its Bazel
# target (//.github/scripts:shellcheck_changed, through .github/scripts/with-legion-base.sh, which
# sets BASE).
#
# The files are the tracked files whose .gitattributes quality-class is shell that the diff from
# BASE to HEAD adds or edits. When that diff changes a .gitattributes file, which decides the
# class, they are also each file of the class at HEAD that was not of it at BASE (git check-attr
# --source reads BASE's .gitattributes files, and fetches any the checkout lacks): a file that was
# of the class at BASE and that the change does not edit passed this check at BASE. When the diff
# changes this script or the image pin below, which decide the check, the files are every file of
# the class. A submodule at a path of the class is no file here: its own repository checks it.
#
# The image is the copy of the actionlint image that .github/ci-images.yaml pins, which holds
# ShellCheck 0.11.0: `tools/quality/internal/tools/shellcheck.go#ShellCheckImage`, the one
# reference the quality report runs ShellCheck from, so the gate and the report run one ShellCheck
# and .github/scripts/check-ci-images.sh holds the pin where it reads it.
#
# One container runs one ShellCheck process per file, the largest file first, as many at once as
# the machine has CPUs and as its available memory holds at 2 GiB each (the largest ShellCheck of
# this tree, over .github/scripts/go_cpu_record.test.sh, peaks at 1.6 GB), the container capped at
# the available memory less 1 GiB, and at no less than 4 GiB. A change with no such file starts no
# container.
#
# Fails when ShellCheck reports an error in a file or exits otherwise (with xargs's status), and
# exits 2 when BASE is unset or names no commit, the shell class lists no tracked file, or the pin
# cannot be read.
#
# Run in the checkout: BASE=<commit> .github/scripts/shellcheck-changed.sh
set -euo pipefail

cd "$(dirname "$0")/../.."

self=.github/scripts/shellcheck-changed.sh
pin=tools/quality/internal/tools/shellcheck.go
shell=':(attr:quality-class=shell)'

if [ -z "${BASE:-}" ]; then
  echo "::error file=$self::ShellCheck has no base: run it through .github/scripts/with-legion-base.sh, which sets BASE from LEGION_BASE_SHA" >&2
  exit 2
fi
git rev-parse --verify --quiet "$BASE^{commit}" > /dev/null || { echo "::error file=$self::BASE ($BASE) names no commit this checkout holds" >&2; exit 2; }
[ -n "$(git ls-files "$shell")" ] || { echo "::error file=.gitattributes::UNKNOWN: the shell class lists no tracked file, so ShellCheck would read nothing" >&2; exit 2; }
image=$(sed -n 's/^const ShellCheckImage = "\([^"]*\)"$/\1/p' "$pin")
[[ $image =~ ^ghcr\.io/cybermonklabs/legion/ci@sha256:[0-9a-f]{64}$ ]] || { echo "::error file=$pin::this check reads the ShellCheck image from the line const ShellCheckImage = \"ghcr.io/cybermonklabs/legion/ci@sha256:<digest>\" of this file, and found '$image'" >&2; exit 2; }

# shellcheck disable=SC2016 # the container's sh expands these
check='shellcheck --norc --severity=error --format=gcc -- "$1" || { s=$?; [ "$s" = 1 ] || echo "::error file=$1::ShellCheck exited $s on this file"; exit 1; }'

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# git diff --quiet exits 1 when the paths differ.
if ! git diff --quiet "$BASE" HEAD -- "$self" "$pin"; then
  echo "The change edits $self or $pin, which decide the check, so ShellCheck reads every shell-class file"
  git ls-files -z -- "$shell" > "$work/changed"
else
  git diff -z --name-only --no-renames --diff-filter=d "$BASE" HEAD -- "$shell" > "$work/changed"
  if ! git diff --quiet "$BASE" HEAD -- ':(glob)**/.gitattributes'; then
    # check-attr -z prints each file's path, the attribute and its value at BASE, each ended by NUL.
    git ls-files -z -- "$shell" | git check-attr --source "$BASE" -z --stdin quality-class |
      while IFS= read -r -d '' f && IFS= read -r -d '' _ && IFS= read -r -d '' class; do
        [ "$class" = shell ] || printf '%s\0' "$f"
      done >> "$work/changed"
  fi
fi
# Each path once, and no submodule, which git checks out as a directory.
sort -zu "$work/changed" | while IFS= read -r -d '' f; do [ -d "$f" ] || printf '%s\0' "$f"; done > "$work/files"
count=$(tr -cd '\0' < "$work/files" | wc -c)
echo "ShellCheck reads $count shell-class files"
[ "$count" -gt 0 ] || exit 0

# -l: a path that is a hard link of another still gets its line.
du -0bl --files0-from="$work/files" | sort -z -k1,1nr | cut -z -f2- > "$work/largest-first"
mem=$(awk '/^MemAvailable:/ {print $2}' /proc/meminfo) # KiB
jobs=$((mem / 2097152))
cpus=$(nproc)
[ "$jobs" -le "$cpus" ] || jobs=$cpus
[ "$jobs" -le "$count" ] || jobs=$count
[ "$jobs" -ge 1 ] || jobs=1
cap=$((mem / 1048576 - 1))
[ "$cap" -ge 4 ] || cap=4
docker run --rm -i --memory "${cap}g" --memory-swap "${cap}g" --mount "type=bind,src=$PWD,dst=/repo" -w /repo --entrypoint xargs "$image" \
  -0 -r -n 1 -P "$jobs" sh -c "$check" sh < "$work/largest-first"
