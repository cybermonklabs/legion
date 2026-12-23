#!/usr/bin/env bash
set -euo pipefail

usage='usage: shellcheck-tree.sh <results directory> <paths file> <attributes file>'
[ "$#" -eq 3 ] || { echo "$usage" >&2; exit 2; }
results=$1 paths=$2 attributes=$3
[ -d "$results" ] || { echo "::error::UNKNOWN: $results is no directory of ShellCheck results" >&2; exit 2; }
[ -s "$paths" ] || { echo "::error::UNKNOWN: $paths lists no path of the tree" >&2; exit 2; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ATTR_NOSYSTEM=1
git -c init.defaultBranch=main init -q "$work/repo"
cp "$attributes" "$work/repo/.gitattributes"
tr '\n' '\0' < "$paths" > "$work/asked"
git -C "$work/repo" check-attr -z --stdin quality-class < "$work/asked" > "$work/answer"
tr '\0' '\n' < "$work/answer" | paste - - - > "$work/classes"
asked=$(tr -cd '\0' < "$work/asked" | wc -c)
answered=$(wc -l < "$work/classes")
[ "$asked" -eq "$answered" ] || { echo "::error::UNKNOWN: git check-attr answered for $answered of $asked paths" >&2; exit 2; }
sed -n 's/\tquality-class\tshell$//p' "$work/classes" > "$work/shell"
[ -s "$work/shell" ] || { echo "::error file=$attributes::UNKNOWN: the shell class lists no path of the tree, so ShellCheck would read nothing" >&2; exit 2; }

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
