#!/usr/bin/env bash
# ShellCheck at error severity over every shell-class file of the tree, as the script its Bazel
# target runs (//.github/scripts:shellcheck_tree, in a test leg of ci.yaml). It runs no ShellCheck
# itself: it reads the results that bazel/shellcheck.bzl's actions wrote, one a file, each cached
# on that file alone, so an edit runs ShellCheck on the files it changes and no other.
#
# The shell class is git's own reading of the root .gitattributes (git check-attr, as
# tools/quality/internal/census reads it) over the paths of //:tree, the tree's every file. Each
# path of that class must have a result: :shellcheck_tree_files (.github/scripts/families/
# tree_checks.bzl) picks the files ShellCheck reads by name and directory, a wider net than the
# class, and a shell-class path outside it fails here by name rather than going unread. A result of
# a file of another class (a fixture under testdata/) is not read.
#
# Each result is ShellCheck's output and then a last line, `exit <status>`. Fails, exit 1, when a
# shell-class file has no result, or ShellCheck reported an error in one (its gcc-format lines are
# printed) or exited otherwise, or its result does not end in that line (an ::error line names the
# file); exits 2 when the class lists no path, so a run that read nothing never passes, or when
# git's answer is malformed.
#
# Usage, from the repository's root: shellcheck-tree.sh <results directory> <paths file> <attributes file>
set -euo pipefail

usage='usage: shellcheck-tree.sh <results directory> <paths file> <attributes file>'
[ "$#" -eq 3 ] || { echo "$usage" >&2; exit 2; }
results=$1 paths=$2 attributes=$3
[ -d "$results" ] || { echo "::error::UNKNOWN: $results is no directory of ShellCheck results" >&2; exit 2; }
[ -s "$paths" ] || { echo "::error::UNKNOWN: $paths lists no path of the tree" >&2; exit 2; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# git reads the attributes as a repository's own root .gitattributes; a path need not exist for
# check-attr to answer for it. No system or global configuration or attributes file counts.
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ATTR_NOSYSTEM=1
git -c init.defaultBranch=main init -q "$work/repo"
cp "$attributes" "$work/repo/.gitattributes"
tr '\n' '\0' < "$paths" > "$work/asked"
git -C "$work/repo" check-attr -z --stdin quality-class < "$work/asked" > "$work/answer"
# One record of three fields (path, attribute, value) for each path asked; no path holds a newline
# or a tab, since no Bazel label does.
tr '\0' '\n' < "$work/answer" | paste - - - > "$work/classes"
asked=$(tr -cd '\0' < "$work/asked" | wc -c)
answered=$(wc -l < "$work/classes")
[ "$asked" -eq "$answered" ] || { echo "::error::UNKNOWN: git check-attr answered for $answered of $asked paths" >&2; exit 2; }
sed -n 's/\tquality-class\tshell$//p' "$work/classes" > "$work/shell"
[ -s "$work/shell" ] || { echo "::error file=$attributes::UNKNOWN: the shell class lists no path of the tree, so ShellCheck would read nothing" >&2; exit 2; }

# The ::error line escapes the file property's %, : and , as GitHub reads them.
annotate() {
  local f=${1//%/%25}
  f=${f//:/%3A}
  echo "::error file=${f//,/%2C}::$2"
}

checked=0 failed=0 missing=()
while IFS= read -r path; do
  result=$results/$path
  if [ ! -f "$result" ]; then
    missing+=("$path")
    continue
  fi
  checked=$((checked + 1))
  mapfile -t lines < "$result"
  status=
  [ "${#lines[@]}" -eq 0 ] || status=${lines[-1]}
  [ "$status" != "exit 0" ] || continue
  failed=$((failed + 1))
  if [[ ! $status =~ ^exit\ [0-9]+$ ]]; then
    annotate "$path" "its ShellCheck result ends in '$status', not in exit <status>"
    continue
  fi
  [ "${#lines[@]}" -eq 1 ] || printf '%s\n' "${lines[@]:0:${#lines[@]}-1}"
  [ "$status" = "exit 1" ] || annotate "$path" "ShellCheck exited ${status#exit } on this file"
done < "$work/shell"

if [ "${#missing[@]}" -gt 0 ]; then
  annotate .github/scripts/families/tree_checks.bzl "these shell-class paths have no ShellCheck result, since :shellcheck_tree_files keeps no file at them; widen its selectors: ${missing[*]}"
fi
echo "ShellCheck read $checked shell-class files: $failed failed, ${#missing[@]} unread"
[ "$failed" -eq 0 ] && [ "${#missing[@]}" -eq 0 ] || exit 1
