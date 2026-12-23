#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 2 ] || [[ ! $2 =~ ^[A-Za-z0-9_-]+$ ]]; then
  echo "usage: ci-anchor.sh <workflow file> <anchor name, without the &>" >&2
  exit 2
fi
file=$1 anchor=$2
[ -r "$file" ] && [ -f "$file" ] || { echo "ci-anchor.sh: cannot read $file" >&2; exit 1; }

mapfile -t values < <(awk -v anchor="$anchor" '
  {
    line = $0
    sub(/^[[:space:]]*(-[[:space:]]+)?/, "", line)
    if (match(line, /^[^#&*]*:[[:space:]]+&/) == 0) next
    rest = substr(line, RLENGTH + 1)
    if (substr(rest, 1, length(anchor)) != anchor) next
    after = substr(rest, length(anchor) + 1)
    if (after != "" && after !~ /^[[:space:]]/) next
    sub(/^[[:space:]]+/, "", after)
    sub(/[[:space:]]+#.*$/, "", after)
    sub(/[[:space:]]+$/, "", after)
    if (after ~ /^".*"$/ || after ~ /^\047.*\047$/) after = substr(after, 2, length(after) - 2)
    printf "%d\t%s\n", NR, after
  }
' "$file")

if [ "${#values[@]}" -eq 0 ]; then
  echo "ci-anchor.sh: $file defines no &$anchor, so the value CI uses there is unknown" >&2
  exit 1
fi
if [ "${#values[@]}" -gt 1 ]; then
  echo "ci-anchor.sh: $file defines &$anchor on ${#values[@]} lines ($(cut -f1 <<< "$(printf '%s\n' "${values[@]}")" | paste -sd, -)), so which one CI uses is not this reader's to choose" >&2
  exit 1
fi
value=${values[0]#*$'\t'}
if [ -z "$value" ]; then
  echo "ci-anchor.sh: $file defines &$anchor with no value on its line (line ${values[0]%%$'\t'*}), which this reader does not follow" >&2
  exit 1
fi
printf '%s\n' "$value"
