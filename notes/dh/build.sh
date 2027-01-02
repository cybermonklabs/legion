#!/usr/bin/env bash
# build.sh <name> <parent ref> <pr|repair>: the commit with the separating cases of the hidden tab; "repair" also holds both test repairs
set -uo pipefail
W=/legion/scratch/tmp/wr/dh; name=$1; cd /legion/scratch/tmp/et/ws/excerpts || exit 1; P=$(git rev-parse "$2^{commit}")
exec 9>/legion/scratch/tmp/wr/th/git.lock; flock 9
S=packages/dispatch/e2e/doc.e2e.ts; T=packages/dispatch/e2e/tools/dispatch-browser-shard-suite.sh; c=cases2.ts; [ "$3" = repair ] && c=cases-repair.ts
git show "$P:$S" | python3 -I -c '
import sys
s=sys.stdin.read(); cases=open(sys.argv[1]).read(); repair=sys.argv[2]=="repair"
a="import { mkdtempSync, rmSync } from \"node:fs\";\n"; b="import { runDispatch } from \"./dispatch-cli\";\n"; h="    spec: \"# Document behind another tab\\n\\nIt stays connected.\\n\",\n"
assert s.count(a)==1 and s.count(b)==1 and s.count(h)==1
if repair:
    s=s.replace(h,"    spec: \"It stays connected.\\n\",\n")
    open(sys.argv[3],"w").write(s)
else:
    s=s.replace(a,"import { spawn } from \"node:child_process\";\n"+a)
sys.stdout.write(s.replace(b,b+"import { documentFrame } from \"./document-frames\";\n")+cases)' $W/$c "$3" $W/doc-fixed.ts > $W/$name.ts || exit 1
idx=$(mktemp -u $W/idx.XXXXXX); export GIT_INDEX_FILE=$idx; git read-tree "$P" || exit 1
git update-index --cacheinfo "100644,$(git hash-object -w --no-filters $W/$name.ts),$S" || exit 1
if [ "$3" = repair ]; then
  git update-index --cacheinfo "100644,$(git hash-object -w --no-filters $W/../th/v3/typing-hold.e2e.ts),packages/dispatch/e2e/typing-hold.e2e.ts" || exit 1
else
  git show "$P:$T" | sed 's/--workers "\$workers" \\$/--workers "$workers" -g "TH case" \\/' > $W/$name.sh; [ "$(grep -c '"TH case"' $W/$name.sh)" = 1 ] || { echo NO-SUITE; exit 1; }
  git update-index --cacheinfo "100755,$(git hash-object -w --no-filters $W/$name.sh),$T" || exit 1
fi
N=$(jj --ignore-working-copy config get user.name) E=$(jj --ignore-working-copy config get user.email)
C=$(printf 'scratch: the hidden tab case with answers held back, not for merge (INFRA-7364)\n\nOmp-Session: 01a2bfd0-743f-76bf-bdca-14032fa9f6e2\nLegion-Role: implementer\n' | GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$E GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$E git commit-tree "$(git write-tree)" -p "$P") || exit 1
rm -f "$idx"; unset GIT_INDEX_FILE; git update-ref "refs/keep/dh-$name" "$C"; echo "COMMIT $name $C on $P"; git diff --stat "$P" "$C" | cat
bash /legion/scratch/tmp/et/bin/push-scratch.sh "$C:scratch/infra-7364-hidden-tab-$name" || exit 1; echo PUSHED
