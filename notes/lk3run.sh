D=/legion/scratch/tmp/fd; C=$(cat $D/lkc3); cd /legion/workspaces/cybermonklabs/legion/infra-10507
for i in $(seq 1 60); do [ -f $D/lk3.pushed ] && break; sleep 5; done
bash $D/again.sh lk3 bash -c '"$LEGION_REMOTE_TEST" "$@" > '$D'/lk3.out 2>&1' _ --ref $C --out $D/lk3.log --bazel //packages/envoy/internal/dispatch/store:store_test_shard_1 --test-arg -test.v --test-arg '-test.run=^(TestHeldRelationLockRuleAllowsOnlyOneExistingRelation|TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce|TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation)$'
grep -aE '(PASSED|FAILED)' $D/lk3.log | cut -c1-140; grep -ao 'legion/2027[^/ ]*' $D/lk3.out | tail -1
bash $D/art.sh 'AccessExclusiveLockOnAHeld|ALockFormWaits|HeldRelationLockRule' lk3
