#!/usr/bin/env bash
# usage: queue5.sh; the lock tests at the next head of #20221, then at the repaired directory change
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd $D; P=packages/envoy/internal/dispatch/store; rm -f $D/{l18,l6}.{sum,out,log}
for f in migration_lock_forms_test.go migration_lock_forms_generator_test.go migration_locks_test.go lock_form_list_test.go README.md; do printf '%s\t%s\n' $P/$f l6/$f; done > l6/edits.tsv
cat > l6/msg <<'M'
test(envoy): a replaced table excuses the lock that its drop needs (INFRA-10507)

The lock test keeps two facts of a table: its drop took the locks of the tables to which it points, and no relation has its
name any more. A table whose name a view took has the first alone. The name counts in the schema of the migrations only, so a
dropped table is not taken for a relation of information_schema.

The reader of the directory fails where it cannot read it.

Omp-Session: 01a2cf7b-d505-7337-86ce-ffa575002d03
Legion-Role: implementer
M
bash bin/mk.sh $(cat lfc3) l6/edits.tsv l6/msg $(cat lfc3) > l6c.new; mv l6c.new l6c; F=$(cat fin18) L=$(cat l6c); echo "fin18 $F l6c $L"; git --git-dir=$G diff --stat $(cat lfc3) $L | cat
cd /legion/workspaces/cybermonklabs/legion/infra-10507
T='TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce|TestHeldRelationLockRuleAllowsOnlyOneExistingRelation|TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation|TestAKeyColumnComesWithTheReadRolesRight'
there $F scratch/INFRA-10507-floor-drops-final
named l18 $F "$T|TestAnEarlierReleasesKeyFillPassesOverTheDroppedMarks" & started l18
there $L scratch/INFRA-10507-lock-form-directory
named l6 $L "$T|TestALockFormMigrationIsListedInOnePlace"
wait; for n in l18 l6; do echo "== $n"; cat $D/$n.sum; grep -aE 'the probe says|_test.go:[0-9]+: ' $D/$n.log | cut -c1-300 | head; done
