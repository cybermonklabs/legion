#!/usr/bin/env bash
# usage: queue.sh; starts the cluster runs one after another, each once the one before has its job. Each run leaves <name>.sum.
unset GIT_DIR GIT_INDEX_FILE; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
# git stays small, so that the pod's memory guard leaves it alone
export GIT_CONFIG_COUNT=5 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_1=8m GIT_CONFIG_KEY_2=pack.windowMemory GIT_CONFIG_VALUE_2=32m GIT_CONFIG_KEY_3=core.packedGitLimit GIT_CONFIG_VALUE_3=64m GIT_CONFIG_KEY_4=core.packedGitWindowSize GIT_CONFIG_VALUE_4=8m
D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; S=//packages/envoy/internal/dispatch/store; E=//packages/envoy
cd /legion/workspaces/cybermonklabs/legion/infra-10507
there() { [ "$(timeout 120 git --git-dir=$G ls-remote origin "refs/heads/$2" | cut -f1)" = "$1" ] || git --git-dir=$G push --force origin "$1:refs/heads/$2" 2>&1 | tail -1; }
named() { n=$1 c=$2 t=$3
  for try in 1 2 3 4 5 6; do rm -f $D/$n.out $D/$n.log; "$LEGION_REMOTE_TEST" --ref $c --out $D/$n.log --bazel $S:store_test_shard_1 --test-arg -test.v --test-arg "-test.run=^($t)\$" > $D/$n.out 2>&1; grep -aqE 'refused the Job|cannot fetch commit' $D/$n.out || break; cp $D/$n.out $D/$n.refused$try; sleep 20; done
  { grep -aE '^//.*(PASSED|FAILED|TIMEOUT)' $D/$n.log; grep -aE -- '--- FAIL' $D/$n.log | cut -c1-300 | head -20; grep -aoh '2027[^/ ]*-[0-9a-f]\{12\}-[0-9a-f]\{4\}' $D/$n.out | tail -1; timeout 200 bash $D/art.sh "$t" $n; } > $D/$n.sum 2>&1; }
many() { n=$1; rm -f $D/$n.out $D/$n.log; bash $D/again.sh $n bash $D/run4.sh "$2" $n "${@:3}" > $D/$n.sum 2>&1; }
started() { for _ in $(seq 1 180); do grep -aq 'runs the test\|job ended' $D/$1.out 2>/dev/null && return; [ -s $D/$1.sum ] && return; sleep 5; done; }
rm -f $D/{lk4,lf,f29,f23,w2s,w29,w23}.{sum,out}
LK=$(cat $D/lkc4) LF=$(cat $D/lfc) F=$(cat $D/fin12) W=$(cat $D/w2c3)
there $LK scratch/INFRA-10507-lock-rule-fix
named lk4 $LK 'TestHeldRelationLockRuleAllowsOnlyOneExistingRelation|TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce|TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation' & started lk4
there $F scratch/INFRA-10507-floor-drops-merge-8
l=(); for i in $(seq 1 30); do [ $i = 23 ] || l+=("$S:store_test_shard_$i"); done
many f29 $F "${l[@]}" & started f29
many f23 $F $S:store_test_shard_23 & started f23
there $LF scratch/INFRA-10507-lock-form-directory
named lf $LF 'TestALockFormMigrationIsListedInOnePlace|TestAKeyColumnComesWithTheReadRolesRight|TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation' & started lf
there $W scratch/INFRA-10507-w2-edit-queue; there $(cat $D/w2c2) scratch/INFRA-10507-w2-queues
many w2s $W $S:store_generated_sql_test $S:store_table_classes_test $S:store_one_source_test $S/storetest:storetest_test $E:squawk_migrations $E/cmd/dispatch:dispatch_previous_schema_test & started w2s
many w29 $W "${l[@]}" & started w29
many w23 $W $S:store_test_shard_23 &
wait; for n in lk4 f29 f23 lf w2s w29 w23; do echo "== $n"; cat $D/$n.sum; done
