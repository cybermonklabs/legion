#!/usr/bin/env bash
# usage: queue28.sh; main + #23076 + #22573 + my change (mb/x1): vets and the named migration tests (runs xxv, xxn)
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
X=$(cat $D/mb/x1); rm -f $D/xxv.{sum,out,log} $D/xxn.{sum,out,log}
there $X scratch/INFRA-10507-floor-drops-on-two
many xxv $X $E:go_vet_linux $E:go_vet_darwin //:gazelle_test //:changelog_fragments_test $E:squawk_migrations $E:edited_migrations $S:store_table_classes_test $S:store_one_source_test
echo "== xxv"; cut -c1-260 $D/xxv.sum
named xxn $X 'TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation|TestALockForm.*|TestAKeyColumnComesWithTheReadRolesRight|TestDrop.*|Test.*RoleHolderMarks.*|Test.*RepoProjects.*|TestContentRowSecurityMigrationMatchesRegistry|TestRetiredIndex.*|TestNarrow.*|Test.*StandingTables.*|TestEveryTable.*'
echo "== xxn"; cut -c1-300 $D/xxn.sum
