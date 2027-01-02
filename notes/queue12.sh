#!/usr/bin/env bash
# usage: queue12.sh; the released servers and their key fill at #20221's head, and the failed parts of the deletions after their repair
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507; rm -f $D/{z20,w8r}.{sum,out,log}
Z=$(cat $D/pr20) W=$(cat $D/w2c8)
there $Z scratch/INFRA-10507-proof-next
( for try in 1 2 3; do "$LEGION_REMOTE_TEST" --ref $Z --out $D/z20.log --two-builds-previous legion-envoy-v103.0.1 --bazel $E/cmd/dispatch:zz_floor_drops_test --bazel $E/cmd/dispatch:zz_key_fill_test > $D/z20.out 2>&1; echo "z20 exit $?" >> $D/z20.out; grep -aqE 'refused the Job|cannot fetch commit' $D/z20.out || break; sleep 30; done
  { grep -aoh '2027[^/ ]*-[0-9a-f]\{12\}-[0-9a-f]\{4\}' $D/z20.out | tail -1; tr -d '\026' < $D/z20.log | grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^ *--- (FAIL|PASS): |zz_[a-z_]*_test.go:[0-9]+: |cap [0-9]+ s' | sed 's/  */ /g' | cut -c1-330 | sort | uniq -c | head -60; } > $D/z20.tmp 2>&1; mv $D/z20.tmp $D/z20.sum ) &
started z20
there $W scratch/INFRA-10507-w2-edit-queue
many w8r $W $S:store_generated_sql_test $S:store_table_classes_test $S/storetest:storetest_test $S:store_test_shard_{3,4,6,7,11,17,18,23,27,29} & started w8r
wait; echo "== z20"; cat $D/z20.sum; echo "== w8r"; cat $D/w8r.sum
