#!/usr/bin/env bash
# usage: queue3.sh; the fix of #22176 and the directory change, one call after another
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
rm -f $D/{lk5,lf}.{sum,out}
for _ in $(seq 1 60); do [ -s $D/lfc2 ] && break; sleep 3; done; LK=$(cat $D/lkc5) LF=$(cat $D/lfc2)
[ ${#LK}${#LF} = 4040 ] || exit 1
there $LK scratch/INFRA-10507-lock-rule-fix
named lk5 $LK 'TestHeldRelationLockRuleAllowsOnlyOneExistingRelation|TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce|TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation' & started lk5
there $LF scratch/INFRA-10507-lock-form-directory
named lf $LF 'TestALockFormMigrationIsListedInOnePlace|TestAKeyColumnComesWithTheReadRolesRight|TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation'
wait; for n in lk5 lf; do echo "== $n"; cat $D/$n.sum; done
