#!/usr/bin/env bash
# usage: queue4.sh; the next head of #20221, then the deletions, each once the run before has its job
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
rm -f $D/{s15,w2}.{sum,out}
for _ in $(seq 1 600); do [ -s $D/w2c4 ] && [ -s $D/lf.out ] && break; sleep 5; done; F=$(cat $D/fin15) W=$(cat $D/w2c4)
[ ${#F}${#W} = 4040 ] || exit 1
l=(); for i in $(seq 1 30); do l+=("$S:store_test_shard_$i"); done
l+=($S:store_generated_sql_test $S:store_table_classes_test $S:store_one_source_test $S/storetest:storetest_test $E:squawk_migrations $E/cmd/dispatch:dispatch_previous_schema_test)
there $F scratch/INFRA-10507-floor-drops-next
started lf
many s15 $F "${l[@]}" & started s15
there $W scratch/INFRA-10507-w2-edit-queue; there $(cat $D/w2c2) scratch/INFRA-10507-w2-queues
many w2 $W "${l[@]}"
wait; for n in s15 w2; do echo "== $n"; cat $D/$n.sum; done
