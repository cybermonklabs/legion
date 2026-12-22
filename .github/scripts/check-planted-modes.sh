#!/usr/bin/env bash
# check-planted-modes.sh [<repository>]: every file the plant keeps under
# tools/quality/internal/plant/testdata is stored with mode 100644, never executable, so the
# repository adds no shell file for the plant (tools/quality/internal/plant/plant.go). Write gives a
# planted shell file its execute bit where it plants it.
#
# It reads the stored mode from git's index (`git ls-files -s`), never from the file system: a
# Bazel test reads its inputs' modes from wherever the action runs, and a remote executor gives
# every input mode 0555, so a Bazel test cannot see the stored mode. .github/scripts/graph-checks.sh
# runs this check on CI's checkout.
#
# <repository> is the checkout to read; the default is the checkout this script is in. It exits 0
# when every listed file is 100644, 1 naming each file stored with another mode, and 2 when git
# fails or lists no file there, since a check that read nothing has not passed.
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

# Each entry is "<mode> <object> <stage><TAB><path>", ended by a NUL.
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
