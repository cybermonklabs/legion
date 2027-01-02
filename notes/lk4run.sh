set -u; unset GIT_DIR GIT_INDEX_FILE
G=/legion/repos/github.com/cybermonklabs/legion/.git; D=/legion/scratch/tmp/fd; cd $D; rm -f lk3.out lk3.log lk4.pushed
A=$(cat lkc3); bash bin/mk.sh $A lk4.tsv lk4.msg $A > lkc4
C=$(cat lkc4); [ ${#C} = 40 ] || { echo "no commit"; exit 1; }
echo "commit $C"; git --git-dir=$G diff --stat $A $C | cat
git --git-dir=$G merge-tree --write-tree $(cat main29) $C | head -2
git --git-dir=$G push origin $C:refs/heads/scratch/INFRA-10507-lock-rule-fix 2>&1 | tail -1
cd /legion/workspaces/cybermonklabs/legion/infra-10507
bash $D/again.sh lk4 bash -c '"$LEGION_REMOTE_TEST" "$@" > '$D'/lk4.out 2>&1' _ --ref $C --out $D/lk4.log --bazel //packages/envoy/internal/dispatch/store:store_test_shard_1 --test-arg -test.v --test-arg '-test.run=^(TestHeldRelationLockRuleAllowsOnlyOneExistingRelation|TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce|TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation)$'
grep -aE '(PASSED|FAILED)' $D/lk4.log | cut -c1-140; grep -aE -- '--- FAIL|says "' $D/lk4.log | cut -c1-300 | head -20; grep -ao 'legion/2027[^/ ]*' $D/lk4.out $D/lk4.log | tail -1
bash $D/art.sh 'AccessExclusiveLockOnAHeld|ALockFormWaits|HeldRelationLockRule' lk4
