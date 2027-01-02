#!/usr/bin/env bash
# usage: queue7.sh; the released servers at #20221's head, #22573 after its merge with its control, and the failed parts of the deletions
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507; rm -f $D/{z18,w6r}.{sum,out,log}
Z=$(cat $D/pr18) L=$(cat $D/l6e) K=$(cat $D/l6k2.c) W=$(cat $D/w2c6)
there $Z scratch/INFRA-10507-proof-next
( for try in 1 2 3; do "$LEGION_REMOTE_TEST" --ref $Z --out $D/z18.log --two-builds-previous legion-envoy-v103.0.1 --bazel $E/cmd/dispatch:zz_floor_drops_test --bazel $E/cmd/dispatch:zz_key_fill_test > $D/z18.out 2>&1; echo "z18 exit $?" >> $D/z18.out; grep -aqE 'refused the Job|cannot fetch commit' $D/z18.out || break; sleep 30; done
  { grep -aoh '2027[^/ ]*-[0-9a-f]\{12\}-[0-9a-f]\{4\}' $D/z18.out | tail -1; tr -d '\026' < $D/z18.log | grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^ *--- (FAIL|PASS): |zz_[a-z_]*_test.go:[0-9]+: |cap [0-9]+ s' | sed 's/  */ /g' | cut -c1-330 | sort | uniq -c | head -60; } > $D/z18.tmp 2>&1; mv $D/z18.tmp $D/z18.sum ) &
started z18
there $W scratch/INFRA-10507-w2-edit-queue
many w6r $W $S:store_table_classes_test $S/storetest:storetest_test $S:store_test_shard_{3,4,12,27,28,29,30} & started w6r
wait; echo done
