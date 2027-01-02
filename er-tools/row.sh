#!/usr/bin/env bash
# usage: row.sh <regex of "<operation>: <row name>"> : a try that runs these recorded rows alone, from whole blocks; prints the commit
set -eu
cd "${CHECKOUT:-/legion/scratch/tmp/er-wt}"
index=$(mktemp -p /legion/scratch/tmp er-index-XXXX); trap 'rm -f "$index"' EXIT
cp "$(git rev-parse --git-path index)" "$index"; export GIT_INDEX_FILE=$index
git add -A -- packages/proof-editor packages/contracts/src packages/envoy/internal/dispatch/docs packages/envoy/internal/dispatch/pmdoc
T=packages/proof-editor/tests/edit-rules.test.ts
blob=$(python3 -I - "$T" "$1" <<'P' | git hash-object -w --stdin
import sys
s=open(sys.argv[1]).read()
a='describe.each(["whole", "named", "parts"] as const)'
assert a in s
s=s.replace(a,'describe.each(["whole"] as const)').replace('const asked = recorded.filter(','const asked = recorded.filter(([name]) => new RegExp(%r).test(name)).filter(' % sys.argv[2]).replace('const STILL_DIFFER: ReadonlyMap<string, string> = new Map([','const STILL_DIFFER: ReadonlyMap<string, string> = new Map([]);\nexport const NOT_NOW = new Map([')
print(s)
P
)
git update-index --cacheinfo "100644,$blob,$T"
commit=$( { echo "try rows"; echo; echo "only: none"; } | git commit-tree "$(git write-tree)" -p HEAD)
unset GIT_INDEX_FILE
/legion/scratch/tmp/er-tools/pushtry.sh "$commit" infra-8402/edits-row-try "${BASE:-$(git rev-parse HEAD)}" >&2
echo "$commit"
