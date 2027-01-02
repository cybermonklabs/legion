#!/usr/bin/env bash
# usage: queue9.sh; store_test in whole at #20221's next head, then the lock tests at #22573's next head
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507; rm -f $D/{s19,l6f}.{sum,out,log}
F=$(cat $D/fin19) L=$(cat $D/l6f)
T='TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce|TestHeldRelationLockRuleAllowsOnlyOneExistingRelation|TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation|TestAKeyColumnComesWithTheReadRolesRight|TestALockFormMigrationIsListedInOnePlace'
there $F scratch/INFRA-10507-floor-drops-final
many s19 $F $S:store_test $S:store_generated_sql_test $S:store_table_classes_test $S:store_one_source_test $S/storetest:storetest_test $E:squawk_migrations $E/cmd/dispatch:dispatch_previous_schema_test & started s19
there $L scratch/INFRA-10507-lock-form-directory
named l6f $L "$T" & started l6f
wait; for n in l6f s19; do echo "== $n"; cat $D/$n.sum; done
