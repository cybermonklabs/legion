D=/legion/scratch/tmp/fd; cd $D
for _ in $(seq 1 400); do grep -aq 'runs the test' $D/lk5.out 2>/dev/null && break; sleep 4; done
g=$(ps -eo pgid,args | awk '/bash .*queue3\.sh$/{print $1; exit}'); R=$(grep -aoE '2027[0-9T]+Z-[0-9a-f]{12}-[0-9a-f]{4}' lk5.out | head -1); J=$(grep -aoE 'legion-rt-[a-z0-9]+' lk5.out | head -1); echo "group $g run $R job $J"
kill -HUP -- -$g; sleep 8
bash follow.sh lk5 $R $J 'AccessExclusiveLockOnAHeld|ALockFormWaits|HeldRelationLockRule' > lk5.follow 2>&1 &
eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
LF=$(cat $D/lfc3); [ ${#LF} = 40 ] || exit 1
there $LF scratch/INFRA-10507-lock-form-directory
named lf $LF 'TestALockFormMigrationIsListedInOnePlace|TestAKeyColumnComesWithTheReadRolesRight|TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce|TestHeldRelationLockRuleAllowsOnlyOneExistingRelation|TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation'
wait; cat $D/lk5.follow; echo "== lf"; cat $D/lf.sum; grep -aE 'the probe says|_test.go:[0-9]+: ' $D/lf.log | cut -c1-300 | head
