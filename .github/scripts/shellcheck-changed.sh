#!/usr/bin/env bash
# The lint job's ShellCheck error gate (.github/ci-notes/ci.md#the-census-of-file-classes-and-the-shellcheck-error-gate).
# It runs ShellCheck 0.11.0, the one the actionlint image of .github/ci-images.yaml carries, with
# --norc --severity=error over each `shell`-class file the change adds or edits from BASE to HEAD,
# or over every `shell`-class file when the change edits what decides that set or the check
# itself: .gitattributes, this script or .github/workflows/ci-job-lint.yaml. It prints each
# finding in gcc form, and an error naming each file whose ShellCheck exited with another status
# than 0 or 1, and exits non-zero when either happened. When the `shell` class lists no tracked
# file it prints UNKNOWN and exits 1, since it would read nothing.
#
# One ShellCheck process per file, in containers of 1 CPU: one process holds the memory of every
# file it read. A file of 400 KiB or more runs alone, capped at the available memory less 1 GiB
# (4 GiB at least); every other file runs 32 to a container, capped at 4 GiB with no swap, as many
# containers at once as the available memory holds in 4 GiB parts, at least one and no more than
# the CPUs. A file whose ShellCheck the cap kills is that file's status alone, which the loop names.
#
# Inputs: BASE, the commit the change is diffed from, fetched one commit deep without blobs when
# the clone lacks it. MEMINFO, the meminfo file the memory is read from (default /proc/meminfo).
#
# Run from the repository's root: BASE=<commit> .github/scripts/shellcheck-changed.sh
# Its tests are in shellcheck-changed.test.sh, which ci.yaml's test job runs.
set -euo pipefail
shopt -s inherit_errexit

image=ghcr.io/cybermonklabs/legion/ci@sha256:b1934ee5f1c509618f2508e6eb47ee0d3520686341fec936f3b79331f9315667
# The loop each container runs over its files: a status other than 0 (clean) or 1 (a finding,
# which ShellCheck prints) is named on the file, and any status other than 0 fails the container.
# shellcheck disable=SC2016 # expanded by the container's sh, not here
check='for f; do shellcheck --norc --severity=error --format=gcc -- "$f" || { s=$?; [ "$s" = 1 ] || echo "::error file=$f::ShellCheck exited $s on this file"; r=1; }; done; exit "${r:-0}"'
alone_bytes=409600
meminfo=${MEMINFO:-/proc/meminfo}
: "${BASE:?BASE names the commit the change is diffed from}"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

git cat-file -e "$BASE^{commit}" 2> /dev/null || git fetch --no-tags --depth=1 --filter=blob:none origin "$BASE"
if [ -z "$(git ls-files ':(attr:quality-class=shell)')" ]; then
  echo "::error file=.gitattributes::UNKNOWN: the shell class lists no tracked file, so ShellCheck would read nothing"
  exit 1
fi
scope=(diff -z --name-only --no-renames --diff-filter=d "$BASE" HEAD)
if [ -n "$(git diff --name-only "$BASE" HEAD -- .gitattributes .github/scripts/shellcheck-changed.sh .github/workflows/ci-job-lint.yaml)" ]; then
  scope=(ls-files -z)
fi
git "${scope[@]}" -- ':(attr:quality-class=shell)' > "$work/files"
echo "ShellCheck reads $(tr -cd '\0' < "$work/files" | wc -c) shell-class files"

: > "$work/alone"
: > "$work/together"
if [ -s "$work/files" ]; then
  while IFS=$'\t' read -r -d '' size f; do
    if [ "$size" -ge "$alone_bytes" ]; then
      printf '%s\0' "$f" >> "$work/alone"
    else
      printf '%s\0' "$f" >> "$work/together"
    fi
  done < <(du -0b --files0-from="$work/files")
fi

if ! read -r jobs cap < <(awk '/^MemAvailable:/ {j = int($2 / 4194304); c = int($2 / 1048576) - 1; print (j < 1 ? 1 : j), (c < 4 ? 4 : c)}' "$meminfo"); then
  echo "::error::$meminfo holds no MemAvailable line, so the containers' memory cannot be sized"
  exit 1
fi
cpus=$(nproc)
jobs=$((jobs > cpus ? cpus : jobs))

mount="type=bind,src=$PWD,dst=/repo"
status=0
xargs -0 -r -n 1 -a "$work/alone" docker run --rm --cpus 1 --memory "${cap}g" --memory-swap "${cap}g" --mount "$mount" -w /repo --entrypoint sh "$image" -c "$check" sh || status=$?
xargs -0 -r -n 32 -P "$jobs" -a "$work/together" docker run --rm --cpus 1 --memory 4g --memory-swap 4g --mount "$mount" -w /repo --entrypoint sh "$image" -c "$check" sh || status=$?
exit "$status"
