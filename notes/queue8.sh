#!/usr/bin/env bash
# usage: queue8.sh; #22573 after its merge, and its control; start it once the runs of queue7 have begun
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507; rm -f $D/{l6e,l6q}.{sum,out,log}
Z=$(cat $D/pr18) L=$(cat $D/l6e) K=$(cat $D/l6k2.c) W=$(cat $D/w2c6)
T='TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce|TestHeldRelationLockRuleAllowsOnlyOneExistingRelation|TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation|TestAKeyColumnComesWithTheReadRolesRight|TestALockFormMigrationIsListedInOnePlace'
there $L scratch/INFRA-10507-lock-form-directory
named l6e $L "$T" & started l6e
there $K scratch/INFRA-10507-lock-form-directory-control
named l6q $K 'TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce' & started l6q
wait; cat $D/l6e.sum $D/l6q.sum; echo done
