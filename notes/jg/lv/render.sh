#!/usr/bin/env bash
# usage: render.sh <base commit>; the four tables leave the key fill on the base: renders the migration on the cluster and writes the commit to jg/lv/l1
D=/legion/scratch/tmp/fd; L=$D/jg/lv; W=$1
eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd $L; rm -f l0 l1 r.out r.log r.sql
python3 -I edit.py $W || exit 1
bash $D/bin/mk.sh $W edits.tsv msg $W > l0; [ -s l0 ] || { echo "no commit"; exit 1; }
cd /legion/workspaces/cybermonklabs/legion/infra-10507
there $(cat $L/l0) scratch/INFRA-10507-w2-leave-key-fill
P=packages/envoy/internal/dispatch/store; M=20270103090000_unused_tables_leave_the_key_fill
"$LEGION_REMOTE_TEST" --ref $(cat $L/l0) --out $L/r.log --sh "set -e; (cd packages/envoy && go test -tags testhooks ./internal/dispatch/store -run '^TestContentRowSecurityMigrationMatchesRegistry\$' -update-content-row-security); git status --short; echo; echo BEGIN-SQL; gzip -9nc $P/migrations/$M.up.sql | base64 -w 180; echo END-SQL" > $L/r.out 2>&1
echo "the run: exit $?"; cd $L
sed -n '/^BEGIN-SQL/,/^END-SQL/p' r.log | grep -v 'SQL$' | tr -d '\r' | base64 -d | gunzip > r.sql
[ -s r.sql ] || { tail -5 r.out | cut -c1-300; grep -aE 'FAIL|\.go:[0-9]+' r.log | head -10 | cut -c1-300; exit 1; }
sed -n '/^ok/,/^BEGIN-SQL/p' r.log | head -8; wc -lc r.sql; grep -oE 'function public\.[a-z_]+' r.sql | sort | uniq -c
grep -cE 'comment_fallback_copies|doc_conditional_edit_queue|embedding_window_states|event_write_ids' r.sql
cp edits.tsv edits1.tsv; printf '%s/migrations/%s.up.sql\t%s\n' $P $M $L/r.sql >> edits1.tsv
bash $D/bin/mk.sh $W edits1.tsv msg $W > l1; cat l1
