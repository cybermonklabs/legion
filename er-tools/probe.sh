#!/usr/bin/env bash
# usage: probe.sh <test file> : a try that runs this file in place of tests/edit-rules.test.ts; prints the commit
set -eu
f=$(realpath "$1"); cd "${CHECKOUT:-/legion/scratch/tmp/er-wt}"
index=$(mktemp -p /legion/scratch/tmp er-index-XXXX); trap 'rm -f "$index"' EXIT
cp "$(git rev-parse --git-path index)" "$index"; export GIT_INDEX_FILE=$index
git add -A -- packages/proof-editor packages/contracts/src
git update-index --cacheinfo "100644,$(git hash-object -w "$f"),packages/proof-editor/tests/edit-rules.test.ts"
commit=$( { echo "try probe"; echo; echo "only: none"; } | git commit-tree "$(git write-tree)" -p HEAD)
unset GIT_INDEX_FILE
/legion/scratch/tmp/er-tools/pushtry.sh "$commit" infra-8402/edits-row-try "${BASE:-$(git rev-parse HEAD)}" >&2
echo "$commit"
