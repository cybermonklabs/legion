#!/usr/bin/env bash
# usage: late.sh; the time of TestALateParentsInsertReachesItsRowsAlone, three runs each on the change and on main, one Job after the other.
D=/legion/scratch/tmp/fd; cd /legion/workspaces/cybermonklabs/legion/infra-10507
for i in $(seq 1 180); do grep -qE 'placed the Job|exit [0-9]+:' $D/w2a.out 2>/dev/null && break; sleep 10; done
run() { bash $D/again.sh $1 bash -c '"$LEGION_REMOTE_TEST" "$@" > '$D'/'$1'.out 2>&1' _ --ref $2 --out $D/$1.log --bazel //packages/envoy/internal/dispatch/store:store_test_shard_1 --test-arg -test.v --test-arg -test.count=3 --test-arg "-test.run=^($3)\$"
  echo "== $1 $2: $(grep -a 'run record receipt' $D/$1.out | tail -1 | cut -c40-170)"; grep -aE '^(--- |PASS|FAIL)|(PASSED|FAILED)' $D/$1.log | cut -c1-160; }
run lateC $(cat $D/fin11) 'TestALateParentsInsertReachesItsRowsAlone|TestAnEarlierReleasesKeyFillPassesOverTheDroppedMarks'
run lateM $(cat $D/main27) 'TestALateParentsInsertReachesItsRowsAlone'
