#!/usr/bin/env bash
# usage: queue22.sh; the revert of #20221 on the join of jg/b2, its rehearsal on two kinds of database, and its checks in Bazel
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
W=$(cat $D/jg/b2); B=eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882; P=packages/envoy/internal/dispatch/store; cd $D/rv; rm -f r1 r2 rh.* $D/rb.{sum,out,log}
bash revert.sh $W $B > built.out 2>&1 || { cat built.out; exit 1; }
tail -1 built.out; R=$(cat r1)
: > edits2.tsv
printf '%s\t%s\n' $P/zz_taken_back_test.go $D/rv/zz_taken_back_test.go $P/testdata/taken_back/check.sh $D/rv/check.sh >> edits2.tsv
for f in $(git --git-dir=$G ls-tree --name-only $W $P/migrations/ | grep -E '/2027010114200[1346]_'); do n=${f##*/}; git --git-dir=$G show $W:$f > first.$n; printf '%s\t%s\n' $P/testdata/taken_back/$n $D/rv/first.$n >> edits2.tsv; done
printf 'Scratch: the rehearsal of the revert\n' > msg2
bash $D/bin/mk.sh $R edits2.tsv msg2 $R > r2; [ -s r2 ] || { echo "no commit"; exit 1; }
echo "revert $R, rehearsal $(cat r2)"
for _ in $(seq 1 400); do grep -aq 'runs the test\|job ended' $D/sf/sf.out 2>/dev/null && break; sleep 5; done
cd /legion/workspaces/cybermonklabs/legion/infra-10507
there $R scratch/INFRA-10507-floor-drops-revert; there $(cat $D/rv/r2) scratch/INFRA-10507-floor-drops-revert-rehearsal
"$LEGION_REMOTE_TEST" --ref $(cat $D/rv/r2) --out $D/rv/rh.log --sh "bash $P/testdata/taken_back/check.sh" > $D/rv/rh.out 2>&1 &
for _ in $(seq 1 400); do grep -aq 'runs the test\|job ended' $D/rv/rh.out 2>/dev/null && break; sleep 5; done
many rb $R $E:go_vet_linux //:gazelle_test //:changelog_fragments_test $E:squawk_migrations $S:store_test $S:store_generated_sql_test $S:store_table_classes_test
wait
echo "== rehearsal"; grep -aoh '2027[^/ ]*-[0-9a-f]\{12\}-[0-9a-f]\{4\}' $D/rv/rh.out | tail -1
grep -aE '^== |edited-migrations: |--- |^(ok|FAIL|panic)|_test\.go:[0-9]+|rehearsal exit|^ ?[MADR?]{1,2} ' $D/rv/rh.log | cut -c1-400 | head -50
echo "== checks"; cut -c1-300 $D/rb.sum
