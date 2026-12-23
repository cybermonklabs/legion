#!/usr/bin/env bash
set -euo pipefail

repo=${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}
dir=tools/quality/internal/plant/testdata
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

if ! git -C "$repo" ls-files -s -z -- "$dir" > "$work/listed" 2> "$work/errors"; then
  echo "::error::git ls-files -s failed in $repo, so the stored modes under $dir are unknown:" >&2
  cat "$work/errors" >&2
  exit 2
fi

n=0
bad=0
while IFS= read -r -d '' entry; do
  n=$((n + 1))
  mode=${entry%% *}
  path=${entry#*$'\t'}
  if [ "$mode" != 100644 ]; then
    echo "::error file=$path::$path is stored with mode $mode, not 100644: the plant adds no shell file or executable file; run git update-index --chmod=-x on it, and store a shell file as <name>.sh.planted"
    bad=1
  fi
done < "$work/listed"

if [ "$n" -eq 0 ]; then
  echo "::error::UNKNOWN: git lists no file under $dir in $repo, so no stored mode was read" >&2
  exit 2
fi
[ "$bad" -eq 0 ] || exit 1
echo "check-planted-modes: all $n files under $dir are stored 100644"
