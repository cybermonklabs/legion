#!/usr/bin/env bash
# run.sh <name> <parent ref> [fix]: the hidden tab's case of doc.e2e.ts on that commit, held and plain, as one Bazel Job
set -uo pipefail
W=/legion/scratch/tmp/wr/dh; name=$1; cd /legion/scratch/tmp/et/ws/excerpts || exit 1; P=$(git rev-parse "$2^{commit}")
exec 9>/legion/scratch/tmp/wr/th/git.lock; flock 9
S=packages/dispatch/e2e/doc.e2e.ts; Y=packages/proof-editor/src/pending-sync.ts; T=packages/dispatch/e2e/tools/dispatch-browser-shard-suite.sh
git show "$P:$S" | python3 -I -c '
import sys
s=sys.stdin.read(); a="import { mkdtempSync, rmSync } from \"node:fs\";\n"; b="import { runDispatch } from \"./dispatch-cli\";\n"
assert s.count(a)==1 and s.count(b)==1
s=s.replace(a,"import { spawn } from \"node:child_process\";\n"+a).replace(b,b+"import { documentFrame } from \"./document-frames\";\n")
sys.stdout.write(s+open(sys.argv[1]).read())' $W/cases.ts > $W/$name.ts || exit 1
git show "$P:$T" | sed 's/--workers "\$workers" \\$/--workers "$workers" -g "TH case" \\/' > $W/$name.sh; [ "$(grep -c '"TH case"' $W/$name.sh)" = 1 ] || { echo NO-SUITE; exit 1; }
idx=$(mktemp -u $W/idx.XXXXXX); export GIT_INDEX_FILE=$idx; git read-tree "$P" || exit 1
git update-index --cacheinfo "100644,$(git hash-object -w --no-filters $W/$name.ts),$S" || exit 1
git update-index --cacheinfo "100755,$(git hash-object -w --no-filters $W/$name.sh),$T" || exit 1
if [ "${3:-}" = fix ]; then
  git show "$P:$Y" | sed 's/return !readOnly && sent.length > 0;/return !readOnly \&\& sent.length > 0 \&\& holdsUnanswered();/' > $W/$name.sync.ts; [ "$(grep -c 'sent.length > 0 && holdsUnanswered()' $W/$name.sync.ts)" = 1 ] || { echo NO-FIX; exit 1; }
  git update-index --cacheinfo "100644,$(git hash-object -w --no-filters $W/$name.sync.ts),$Y" || exit 1
fi
N=$(jj --ignore-working-copy config get user.name) E=$(jj --ignore-working-copy config get user.email)
C=$(printf 'scratch: the hidden tab case many times, not for merge (INFRA-7364)\n\nOmp-Session: 01a2bfd0-743f-76bf-bdca-14032fa9f6e2\nLegion-Role: implementer\n' | GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$E GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$E git commit-tree "$(git write-tree)" -p "$P") || exit 1
rm -f "$idx"; unset GIT_INDEX_FILE; git update-ref "refs/keep/dh-$name" "$C"; echo "COMMIT $name $C on $P"; git diff --stat "$P" "$C" | cat
bash /legion/scratch/tmp/et/bin/push-scratch.sh "$C:scratch/infra-7364-hidden-tab-$name" || exit 1; echo PUSHED; flock -u 9
cd /legion/scratch/tmp; export RT_TURN_ARRIVED_NS=1798621000000000000
env LEGION_REMOTE_TEST=/legion/scratch/tmp/el/combined-runner/legion-remote-test.sh rt-turn/rt-turn.sh --ref "$C" --project infra --bazel //packages/dispatch:e2e_full_shard_1050 --class build-nosandbox --cpus 8 --mem 24Gi --deadline 7200
echo "JOB EXIT $?"
