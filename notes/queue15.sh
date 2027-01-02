#!/usr/bin/env bash
# usage: queue15.sh; #20221's head joined with the train's group g0102-5: the store suite, the vet and the tests in files both sides changed
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507; rm -f $D/jgr.{sum,out,log}
W=$(cat $D/jg/c1); there $W scratch/INFRA-10507-floor-drops-on-g0102-5
A=$E/internal/dispatch
many jgr $W $E:go_vet_linux //:gazelle_test $E:squawk_migrations $E:edited_migrations $S:store_test $S:store_generated_sql_test $S:store_table_classes_test $S:store_one_source_test $S/storetest:storetest_test $E/cmd/dispatch:dispatch_previous_schema_test $A/asof:asof_test $A/api/tests/projects:projects_test $A/api/tests/issuestate:issuestate_test
cat $D/jgr.sum
