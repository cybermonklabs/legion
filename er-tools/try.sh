#!/usr/bin/env bash
# usage: CHECKOUT=<checkout> try.sh <branch part, such as rules or written> ["show: 10" "only: move" "ways: whole,parts"]
set -eu
checkout=${CHECKOUT:-/legion/scratch/tmp/er-wt}; part=$1; shift
cd "$checkout"
index=$(mktemp -p /legion/scratch/tmp er-index-XXXX); trap 'rm -f "$index"' EXIT
cp "$(git rev-parse --git-path index)" "$index"; export GIT_INDEX_FILE=$index
git add -A -- packages/proof-editor packages/contracts/src packages/envoy/internal/dispatch/docs packages/envoy/internal/dispatch/pmdoc
tree=$(git write-tree)
commit=$( { echo "try $part"; echo; printf '%s\n' "$@"; } | git commit-tree "$tree" -p HEAD)
unset GIT_INDEX_FILE
/legion/scratch/tmp/er-tools/pushtry.sh "$commit" "infra-8402/edits-$part-try" "${BASE:-$(git rev-parse HEAD)}" >&2
echo "$commit"
