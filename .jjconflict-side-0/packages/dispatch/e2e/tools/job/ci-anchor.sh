#!/usr/bin/env bash
# ci-anchor.sh <workflow file> <anchor>: print the value of the YAML anchor &<anchor> that one line
# of the file defines, as in `image: &browser-image ghcr.io:443/...@sha256:...`. browser-job.sh reads
# ci.yaml's `&browser-image` and `&browser-options` this way at the commit it runs, so the Job runs
# the image, and keys the options, that CI's test-browser job does at that commit.
#
# The value is the rest of that line: a trailing ` #` comment is dropped, and one pair of quotes
# around the whole value is taken off. Exit 0 with the value on stdout. Exit 1 when the file cannot
# be read, defines the anchor on no line or on more than one, or gives it no value on its line,
# with the file and the anchor named on stderr. Exit 2 on a bad command line.
set -euo pipefail

if [ "$#" -ne 2 ] || [[ ! $2 =~ ^[A-Za-z0-9_-]+$ ]]; then
  echo "usage: ci-anchor.sh <workflow file> <anchor name, without the &>" >&2
  exit 2
fi
file=$1 anchor=$2
[ -r "$file" ] && [ -f "$file" ] || { echo "ci-anchor.sh: cannot read $file" >&2; exit 1; }

# Each line that defines the anchor: a mapping key or a list item, then &<anchor> as a token of its
# own, then the value. An alias (*<anchor>) defines nothing and is not matched.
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
