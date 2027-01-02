unset GIT_DIR GIT_INDEX_FILE; G=/legion/repos/github.com/cybermonklabs/legion/.git; D=/legion/scratch/tmp/fd; C=$(cat $D/lfc); [ ${#C} = 40 ] || exit 1
git --git-dir=$G push origin $C:refs/heads/scratch/INFRA-10507-lock-form-directory 2>&1 | tail -1
for _ in $(seq 1 240); do grep -aq 'pod .* runs the test\|job ended' $D/lk4.out 2>/dev/null && break; sleep 10; done
cd /legion/workspaces/cybermonklabs/legion/infra-10507
bash $D/again.sh lf bash -c '"$LEGION_REMOTE_TEST" "$@" > '$D'/lf.out 2>&1' _ --ref $C --out $D/lf.log --bazel //packages/envoy/internal/dispatch/store:store_test_shard_1 --test-arg -test.v --test-arg '-test.run=^(TestALockFormMigrationIsListedInOnePlace|TestAKeyColumnComesWithTheReadRolesRight|TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation)$'
grep -aE '(PASSED|FAILED)' $D/lf.log | cut -c1-140; grep -aE -- '--- FAIL' $D/lf.log | cut -c1-300 | head -20; grep -aoh '2027[^/ ]*-[0-9a-f]\{12\}-[0-9a-f]\{4\}' $D/lf.out | tail -1
bash $D/art.sh 'AccessExclusiveLockOnAHeld|ListedInOnePlace|KeyColumnComes' lf
