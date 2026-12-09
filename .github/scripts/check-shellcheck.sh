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
# (.github/ci-notes/ci.md#the-census-of-file-classes-and-the-shellcheck-error-gate)
#
# The base is the commit the run is measured against, CI_BASE_SHA
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against), which
# //.github/scripts:shellcheck_check passes. Where the checkout lacks it (a checkout one commit
# deep), it is fetched from origin, one commit deep and without blobs: the diff of two trees needs
# no blob.
#
# CI_COMPARISON_KIND=none, with no base argument, is the explicit no-base fact of a local plan
# with no base, which //.github/scripts:shellcheck_check passes in place of the base. With no base
# the files the change adds or edits are unknown, and reading the whole class instead would be
# another scope. So the check fetches nothing and reads no file: once the class census passes, it
# prints a line that starts `INCOMPLETE:` and names the missing base, prints no pass, and exits 0.
# Bazel's test result has only pass and fail, so the target passes, and under Bazel the check also
# writes that line, its incomplete marker, into a *.part file of
# TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR, the test's annotations: `bazel-shards run` reads it and
# ranks the run incomplete, below another check's failure and above a pass (the run section of
# tools/bazelci/cmd/bazel-shards/main.go). Outside Bazel the variable is unset, and the check
# writes no marker; no other path writes one. A census that fails still fails, before any
# incomplete line or marker. CI_COMPARISON_KIND of another value, or the fact beside a base
# argument, exits 2.
#
# One ShellCheck process per file: one process holds the memory of every file it read, and the
# largest shell files take gigabytes alone. So a file of 400 KiB or more runs alone, one after
# another. The rest run from a per-file queue, starting the next file as soon as a slot is free,
# with as many files at once as the available memory holds in 4 GiB parts, at least one and no
# more than the CPUs. A file with a finding prints it in gcc form; any other status of ShellCheck
# on a file prints an error naming the file and the status.
#
# Usage: .github/scripts/check-shellcheck.sh <base commit>
#        CI_COMPARISON_KIND=none .github/scripts/check-shellcheck.sh
# ShellCheck is the one first on PATH (the target holds the pinned one, bazel/tools/defs.bzl).
set -euo pipefail

if [ -n "${CI_COMPARISON_KIND+set}" ]; then
  if [ "$CI_COMPARISON_KIND" != none ] || [ $# -ne 0 ]; then
    echo "::error file=.github/scripts/check-shellcheck.sh::CI_COMPARISON_KIND is '$CI_COMPARISON_KIND' with $# base argument(s): a plan with no base passes none and no base, and a plan with a base passes the base alone" >&2
    exit 2
  fi
  base=
else
  base=${1:?usage: check-shellcheck.sh <base commit>}
fi
cd "$(dirname "$0")/../.."

if [ -n "$base" ] && ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  git fetch --no-tags --depth=1 --filter=blob:none origin "$base"
fi
[ -n "$(git ls-files ':(attr:quality-class=shell)')" ] ||
  { echo "::error file=.gitattributes::UNKNOWN: the shell class lists no tracked file, so ShellCheck would read nothing" >&2; exit 1; }
if [ -z "$base" ]; then
  incomplete="INCOMPLETE: ShellCheck read no file: this run has no base (CI_COMPARISON_KIND=none), so the shell-class files the change adds or edits are unknown"
  echo "$incomplete"
  if [ -n "${TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR:-}" ]; then
    printf '%s\n' "$incomplete" > "$TEST_UNDECLARED_OUTPUTS_ANNOTATIONS_DIR/check-shellcheck-incomplete.part"
  fi
  exit 0
fi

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
echo "ShellCheck $(shellcheck --version | sed -n 's/^version: //p') reads $(tr -cd '\0' < "$scratch/shell-files" | wc -c) shell-class files"

# A process substitution loses du's status, even after valid rows. Partition only a complete
# inventory, so an unreadable selected path cannot silently leave a smaller passing scan.
if ! du -0b --files0-from="$scratch/shell-files" > "$scratch/sizes"; then
  echo "::error::ShellCheck size inventory failed; refusing an incomplete file population" >&2
  exit 1
fi

: > "$scratch/alone"
: > "$scratch/together"
while IFS=$'\t' read -r -d '' size file; do
  if [ "$size" -ge 409600 ]; then printf '%s\0' "$file" >> "$scratch/alone"; else printf '%s\0' "$file" >> "$scratch/together"; fi
done < "$scratch/sizes"
read -r jobs < <(awk '/^MemAvailable:/ { j = int($2 / 4194304); print (j < 1 ? 1 : j) }' /proc/meminfo)
jobs=$((jobs > $(nproc) ? $(nproc) : jobs))

# shellcheck disable=SC2016 # the check's own script, expanded by the shell xargs starts
check='for f; do shellcheck --norc --severity=error --format=gcc -- "$f" || { s=$?; [ "$s" = 1 ] || echo "::error file=$f::ShellCheck exited $s on this file"; r=1; }; done; exit "${r:-0}"'
alone=0
xargs -0 -r -n 1 -a "$scratch/alone" bash -c "$check" sh || alone=$?
xargs -0 -r -n 1 -P "$jobs" -a "$scratch/together" bash -c "$check" sh
exit "$alone"
