#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."

list=packages/dispatch/e2e/acceptance/root-deletes.txt
words='kept for one'
words+=' release'
id_shape='[a-z0-9][a-z0-9-]*'

[ -r "$list" ] || {
  echo "check-kept-for-one-release: $list cannot be read" >&2
  exit 2
}

matches=$(mktemp)
findings=$(mktemp)
trap 'rm -f "$matches" "$findings"' EXIT

run() {
  local status=0
  "$@" >> "$matches" || status=$?
  if [ "$status" -gt 1 ]; then
    echo "check-kept-for-one-release: the search with $1 failed (exit $status)" >&2
    exit 2
  fi
}

declare -A listed=()
listed_ids=()
number=0
tab=$'\t'
while IFS= read -r line || [ -n "$line" ]; do
  number=$((number + 1))
  trimmed=${line//[[:space:]]/}
  if [ -z "$trimmed" ] || [[ $line == "#"* ]]; then
    continue
  fi
  tabs=${line//[^$tab]/}
  id=${line%%"$tab"*}
  rest=${line#*"$tab"}
  thing=${rest%%"$tab"*}
  holds=${rest#*"$tab"}
  if [ "${#tabs}" -ne 2 ] || [ -z "${thing//[[:space:]]/}" ] || [ -z "${holds//[[:space:]]/}" ]; then
    printf '%s:%s: is not an id, the thing and what holds it, each after a tab\n' "$list" "$number" >> "$findings"
    continue
  fi
  if ! [[ $id =~ ^${id_shape}$ ]]; then
    printf '%s:%s: names the id "%s", which is no id\n' "$list" "$number" "$id" >> "$findings"
    continue
  fi
  if [ -n "${listed[$id]:-}" ]; then
    printf '%s:%s: lists "%s" a second time\n' "$list" "$number" "$id" >> "$findings"
    continue
  fi
  listed[$id]=$number
  listed_ids+=("$id")
done < "$list"
if [ "${#listed_ids[@]}" -eq 0 ]; then
  printf '%s:1: lists no kept thing\n' "$list" >> "$findings"
fi

marker_regex="$words: ($id_shape)[[:blank:]"$'\r'"]*\$"
run git -c core.quotePath=false grep -n -I -E --untracked -e "$marker_regex" -- . ":(exclude)$list"
run git -c core.quotePath=false grep -n -I -E -e "$marker_regex" -- . ":(exclude)$list"

declare -A marked=()
markers=0
while IFS= read -r hit; do
  path=${hit%%:*}
  rest=${hit#*:}
  line=${rest%%:*}
  text=${rest#*:}
  [[ $text =~ $marker_regex ]] || continue
  id=${BASH_REMATCH[1]}
  markers=$((markers + 1))
  marked[$id]=1
  if [ -z "${listed[$id]:-}" ]; then
    printf '%s:%s: a marker names the id "%s", which %s does not list\n' "$path" "$line" "$id" "$list" >> "$findings"
  fi
done < <(sort -u "$matches")

for id in "${listed_ids[@]}"; do
  if [ -z "${marked[$id]:-}" ]; then
    printf '%s:%s: lists "%s", and no marker in the repository names it\n' "$list" "${listed[$id]}" "$id" >> "$findings"
  fi
done

if [ -s "$findings" ]; then
  while IFS= read -r finding; do
    path=${finding%%:*}
    rest=${finding#*:}
    echo "::error file=$path,line=${rest%%:*}::$finding"
  done < "$findings"
  echo "check-kept-for-one-release: $(wc -l < "$findings") finding(s). Each thing kept for one release is a line of $list and"
  echo "  is marked, in every place that serves it, by a comment ending in the words, a colon and its id."
  echo "  List the id of a new marker, or drop a list line no place serves any more."
  exit 1
fi

echo "check-kept-for-one-release: each of the ${#listed_ids[@]} ids $list lists is named by a marker, and each of the $markers markers names a listed id"
