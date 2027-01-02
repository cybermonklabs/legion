#!/usr/bin/env bash
# keep.sh: puts the scripts of the two browser cases beside the notes on the notes branch
set -uo pipefail
cd /legion/scratch/tmp/et/ws/excerpts || exit 1; exec 9>/legion/scratch/tmp/wr/th/git.lock; flock 9
W=/legion/scratch/tmp/wr; P=$(git rev-parse refs/keep/notes); idx=$(mktemp -u $W/th/idx.XXXXXX); export GIT_INDEX_FILE=$idx; git read-tree "$P" || exit 1
for f in th/run.sh th/run2.sh th/run3.sh th/suite.sh th/fixed.ts th/typing-hold.e2e.ts th/v2/typing-hold.e2e.ts th/v3/typing-hold.e2e.ts th/then-held2.sh th/keep.sh dh/run.sh dh/cases.ts dh/cases2.ts dh/cases-repair.ts dh/build.sh dh/job.sh dh/doc-fixed.ts ap/cases.ts ap/cases2.ts ap/cases3.ts ap/build.sh ap/build-hold.sh ap/chain3.sh ap/sum.sh th/body690.md th/msg690.txt th/repair.sh dry.sh dryjob.sh job8.txt body.md msgfinal.txt final.sh; do git update-index --add --cacheinfo "100644,$(git hash-object -w --no-filters $W/$f),notes/$f" || exit 1; done
N=$(jj --ignore-working-copy config get user.name) E=$(jj --ignore-working-copy config get user.email)
C=$(printf 'scratch: the scripts of two browser cases, not for merge (INFRA-7364)\n\nOmp-Session: 01a2bfd0-743f-76bf-bdca-14032fa9f6e2\nLegion-Role: implementer\n' | GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$E GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$E git commit-tree "$(git write-tree)" -p "$P") || exit 1
rm -f "$idx"; unset GIT_INDEX_FILE; git update-ref refs/keep/notes "$C"; echo "NOTES $C"
bash /legion/scratch/tmp/et/bin/push-scratch.sh "$C:scratch/infra-7364-waiting-edits-notes" && echo PUSHED
