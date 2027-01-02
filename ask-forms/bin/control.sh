#!/usr/bin/env bash
# control.sh <commit>: a commit whose view answers no edge of an ask, for the negative control of the two-build test
set -euo pipefail
cd "$LEGION_WORKSPACE"; M=packages/envoy/internal/dispatch/store/migrations/20270102053419_graph_edges_asks_from_the_store.up.sql
f="$TMPDIR/af60/control.sql"; git show "$1:$M" > "$f"
python3 -I - "$f" <<'P'
import sys
p=sys.argv[1]; s=open(p).read()
for a,b in (("           or (tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by'))\n",""),("           or (tuple.from_kind = 'ask' and tuple.kind = 'followed_by')\n","")):
    assert s.count(a)==1,a; s=s.replace(a,b)
open(p,'w').write(s)
P
export GIT_INDEX_FILE="$TMPDIR/af60/index.control"; trap 'rm -f "$GIT_INDEX_FILE"' EXIT
git read-tree "$1"; git update-index --cacheinfo "100644,$(git hash-object -w "$f"),$M"
printf 'Control: the view answers no edge of an ask, so the two-build test must fail (INFRA-10507)\n\nOmp-Session: 01a2d449-073a-732f-86fd-939d2c936588\nLegion-Role: implementer\n' > "$TMPDIR/af60/control.txt"
c=$(git commit-tree "$(git write-tree)" -p "$1" -F "$TMPDIR/af60/control.txt"); echo "$c" > "$TMPDIR/af60/control-commit"
git diff --stat "$1" "$c" | cat; git -c pack.threads=1 -c pack.windowMemory=16m -c pack.window=2 push --force origin "$c:refs/heads/scratch/INFRA-10507-implementer-2-control"
