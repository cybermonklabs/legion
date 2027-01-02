#!/usr/bin/env bash
set -euo pipefail
W=/legion/scratch/tmp/wr; D=packages/envoy/internal/dispatch/docs
cd /legion/scratch/tmp/et/ws/excerpts; P=$(git rev-parse refs/keep/wr5)
idx=$(mktemp $W/idx.XXXXXX); rm -f $idx; trap 'rm -f $idx' EXIT; export GIT_INDEX_FILE=$idx; git read-tree $P
for f in packages/envoy/ARCHITECTURE.md $D/{guarded_markers,waiting_messages,page_update_check,read_behind_test,commit_classification_test,guarded_markers_test}.go; do git update-index --cacheinfo "100644,$(git hash-object -w --no-filters $W/m/$f),$f"; done
N=$(jj --ignore-working-copy config get user.name) E=$(jj --ignore-working-copy config get user.email)
C=$({ cat $W/msg5.txt; printf '\nOmp-Session: 01a2bfd0-743f-76bf-bdca-14032fa9f6e2\nLegion-Role: implementer\n'; } | GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$E GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$E git commit-tree "$(git write-tree)" -p $P)
unset GIT_INDEX_FILE; git update-ref refs/keep/wr6 $C; echo "COMMIT $C"; git diff --stat $P $C; git diff $P $C > $W/wr6.diff
git diff --stat refs/keep/repairs-5 $C -- $D/page_update_check.go $D/waiting_messages.go
cd /legion/scratch/tmp; bash et/bin/push-scratch.sh "$C:infra-7364-waiting-in-order-3"; echo PUSHED
export RT_TURN_ARRIVED_NS=1798621000000000000; set +e
bash et/bin/queue-sh.sh waiting5 "$C" "$(cat $W/job5.txt)" --class build-nosandbox --request-limits --cpus 8 --mem 24Gi --postgres-mem 10Gi --postgres-cpus 4 --deadline 7200
echo "JOB EXIT $?"
