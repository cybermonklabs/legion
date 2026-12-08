#!/usr/bin/env bash
# ShellCheck at error severity over each `shell`-class file (the root .gitattributes' quality-class)
# that the change adds or edits: `git diff --no-renames --diff-filter=d` from the base commit to
# HEAD, through the pathspec `:(attr:quality-class=shell)`. When the change edits .gitattributes,
# this file or the shellcheck rows of .github/ci-tools.yaml, it reads every `shell`-class file
# instead, because a reclassified file or another ShellCheck then reaches files the diff does
# not list. `--norc` and no `-x` make the result for each file depend on that
# file alone, so once main holds no error, the changed files are the whole set that can hold a new
# one. When the class lists no tracked file it fails UNKNOWN: an edit of .gitattributes that leaves
# the class empty would leave this nothing to read and a pass.
# (.github/ci-notes/ci-job-lint.md#the-census-of-file-classes-and-the-shellcheck-error-gate-1)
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
# more than the CPUs. A file with a finding prints it in gcc form; any other status of ShellCheck
# on a file prints an error naming the file and the status.
#
# Usage: .github/scripts/check-shellcheck.sh <base commit>
# ShellCheck is the one first on PATH (the target holds the pinned one, bazel/tools/defs.bzl).
set -euo pipefail

base=${1:?usage: check-shellcheck.sh <base commit>}
cd "$(dirname "$0")/../.."

if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  git fetch --no-tags --depth=1 --filter=blob:none origin "$base"
fi
[ -n "$(git ls-files ':(attr:quality-class=shell)')" ] ||
  { echo "::error file=.gitattributes::UNKNOWN: the shell class lists no tracked file, so ShellCheck would read nothing" >&2; exit 1; }

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
scope=(diff -z --name-only --no-renames --diff-filter=d "$base" HEAD)
if [ -n "$(git diff --name-only "$base" HEAD -- .gitattributes .github/scripts/check-shellcheck.sh)" ]; then
  scope=(ls-files -z)
elif [ -n "$(git diff --name-only "$base" HEAD -- .github/ci-tools.yaml)" ]; then
  # Only the ShellCheck rows change which executable reads the selected files. An unreadable
  # manifest or an empty selection cannot establish that the executable stayed the same.
  if ! PYTHONDONTWRITEBYTECODE=1 python3 - "$base" <<'PY'
import pathlib
import subprocess
import sys

import yaml


def shellcheck_rows(raw):
    document = yaml.safe_load(raw)
    if not isinstance(document, dict):
        raise ValueError("the tool manifest is not a mapping")
    rows = []
    for section in ("pins", "tools"):
        entries = document.get(section, [])
        if not isinstance(entries, list):
            raise ValueError("the tool rows are not a list")
        for row in entries:
            if not isinstance(row, dict) or not isinstance(row.get("name"), str):
                raise ValueError("a tool row has no name")
            name = row["name"]
            if name == "shellcheck" or name.startswith("shellcheck-"):
                rows.append((section, row))
    if not rows:
        raise ValueError("the tool manifest has no ShellCheck rows")
    return rows


try:
    before = subprocess.run(
        ["git", "show", f"{sys.argv[1]}:.github/ci-tools.yaml"],
        check=True, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
    ).stdout
    after = pathlib.Path(".github/ci-tools.yaml").read_bytes()
    sys.exit(shellcheck_rows(before) != shellcheck_rows(after))
except (OSError, subprocess.CalledProcessError, ValueError, yaml.YAMLError):
    sys.exit(1)
PY
  then
    scope=(ls-files -z)
  fi
fi
git "${scope[@]}" -- ':(attr:quality-class=shell)' > "$scratch/shell-files"
echo "ShellCheck $(shellcheck --version | sed -n 's/^version: //p') reads $(tr -cd '\0' < "$scratch/shell-files" | wc -c) shell-class files"

: > "$scratch/alone"
: > "$scratch/together"
while IFS=$'\t' read -r -d '' size file; do
  if [ "$size" -ge 409600 ]; then printf '%s\0' "$file" >> "$scratch/alone"; else printf '%s\0' "$file" >> "$scratch/together"; fi
done < <(du -0b --files0-from="$scratch/shell-files")
read -r jobs < <(awk '/^MemAvailable:/ { j = int($2 / 4194304); print (j < 1 ? 1 : j) }' /proc/meminfo)
jobs=$((jobs > $(nproc) ? $(nproc) : jobs))

# shellcheck disable=SC2016 # the check's own script, expanded by the shell xargs starts
check='for f; do shellcheck --norc --severity=error --format=gcc -- "$f" || { s=$?; [ "$s" = 1 ] || echo "::error file=$f::ShellCheck exited $s on this file"; r=1; }; done; exit "${r:-0}"'
alone=0
xargs -0 -r -n 1 -a "$scratch/alone" bash -c "$check" sh || alone=$?
xargs -0 -r -n 1 -P "$jobs" -a "$scratch/together" bash -c "$check" sh
exit "$alone"
