#!/usr/bin/env bash
# build.sh <name> <parent ref> [cases file]: the approval case of a caret in a numbered list, 55 times with a record, on that commit; pushed to scratch
set -uo pipefail
W=/legion/scratch/tmp/wr/ap; name=$1; cd /legion/scratch/tmp/et/ws/excerpts || exit 1; P=$(git rev-parse "$2^{commit}")
exec 9>/legion/scratch/tmp/wr/th/git.lock; flock 9
S=packages/dispatch/e2e/approval.e2e.ts; T=packages/dispatch/e2e/tools/dispatch-browser-shard-suite.sh; Y=$(git show "$P:packages/dispatch/e2e/document-frames.ts" | grep -E '^import (\* as Y|.*\bY\b)' | head -1)
git show "$P:$S" | python3 -I -c '
import sys
s=sys.stdin.read(); a="import { setTimeout as sleep } from \"node:timers/promises\";\n"; b="import { coveredPresses } from \"./design-audits\";\n"
assert s.count(a)==1 and s.count(b)==1 and s.count("const SETTLED_MS")==1 and "yjs" not in s
s=s.replace(a,"import { spawn } from \"node:child_process\";\n"+a).replace(b,b+"import { documentFrame } from \"./document-frames\";\n"+sys.argv[2]+"\n")
sys.stdout.write(s+open(sys.argv[1]).read())' $W/${3:-cases.ts} "${Y:-import * as Y from \"yjs\";}" > $W/$name.ts || exit 1
git show "$P:$T" | sed 's/--workers "\$workers" \\$/--workers "$workers" $([[ "${specs[*]}" == *approval* ]] \&\& printf %s "-g TH.case") \\/' > $W/$name.sh; [ "$(grep -c 'TH.case' $W/$name.sh)" = 1 ] || { echo NO-SUITE; exit 1; }
idx=$(mktemp -u $W/idx.XXXXXX); export GIT_INDEX_FILE=$idx; git read-tree "$P" || exit 1
git update-index --cacheinfo "100644,$(git hash-object -w --no-filters $W/$name.ts),$S" || exit 1
git update-index --cacheinfo "100755,$(git hash-object -w --no-filters $W/$name.sh),$T" || exit 1
N=$(jj --ignore-working-copy config get user.name) E=$(jj --ignore-working-copy config get user.email)
C=$(printf 'scratch: the approval case of a caret in a numbered list, many times, not for merge (INFRA-7364)\n\nOmp-Session: 01a2bfd0-743f-76bf-bdca-14032fa9f6e2\nLegion-Role: implementer\n' | GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$E GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$E git commit-tree "$(git write-tree)" -p "$P") || exit 1
rm -f "$idx"; unset GIT_INDEX_FILE; git update-ref "refs/keep/ap-$name" "$C"; echo "COMMIT $name $C on $P"; git diff --stat "$P" "$C" | cat
bash /legion/scratch/tmp/et/bin/push-scratch.sh "$C:scratch/infra-7364-approval-caret-$name" || exit 1; echo PUSHED
