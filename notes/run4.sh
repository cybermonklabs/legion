#!/usr/bin/env bash
set -euo pipefail
W=/legion/scratch/tmp/wr; D=packages/envoy/internal/dispatch/docs
cd /legion/scratch/tmp/et/ws/excerpts
R=$(git rev-parse refs/keep/repairs-5) P=$(git rev-parse 'refs/keep/waiting-rows^')
T=$(git merge-tree --write-tree --merge-base=$P $R refs/keep/wr3); echo "TREE $T"
rm -rf $W/m; mkdir -p $W/m; git archive $T packages/envoy/ARCHITECTURE.md packages/envoy/.changes/unreleased $D | tar -x -C $W/m
python3 -I $W/follow.py; test -z "$(gofmt -l $W/m/$D)"
idx=$(mktemp $W/idx.XXXXXX); rm -f $idx; trap 'rm -f $idx' EXIT; export GIT_INDEX_FILE=$idx; git read-tree $T
for f in packages/envoy/ARCHITECTURE.md $D/tree.go $D/preloaded_edit_test.go $D/document_copy_test.go; do git update-index --cacheinfo "100644,$(git hash-object -w --no-filters $W/m/$f),$f"; done
N=$(jj --ignore-working-copy config get user.name) E=$(jj --ignore-working-copy config get user.email)
C=$({ cat $W/msg4.txt; printf '\nOmp-Session: 01a2bfd0-743f-76bf-bdca-14032fa9f6e2\nLegion-Role: implementer\n'; } | GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$E GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$E git commit-tree "$(git write-tree)" -p $R)
unset GIT_INDEX_FILE; git update-ref refs/keep/wr5 $C; echo "COMMIT $C"; git diff --stat $R $C | tail -32
git diff refs/keep/wr3 $C -- $D/guarded_markers.go $D/page_update_check.go $D/waiting_messages.go | head -5; git diff $R $C > $W/wr5.diff
cd /legion/scratch/tmp; bash et/bin/push-scratch.sh "$C:infra-7364-waiting-in-order-3"; echo PUSHED
export RT_TURN_ARRIVED_NS=1798621000000000000; set +e
bash et/bin/queue-sh.sh waiting4 "$C" "$(cat $W/job4.txt)" --class build-nosandbox --request-limits --cpus 8 --mem 24Gi --postgres-mem 10Gi --postgres-cpus 4 --deadline 7200
echo "JOB EXIT $?"
