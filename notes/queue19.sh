#!/usr/bin/env bash
# usage: queue19.sh; the long tests of the same commit, launched once the run of the vets has been placed
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507; rm -f $D/jb.{sum,out,log}
while [ ! -e $D/jg/pushed5b ]; do sleep 5; done
sleep 5; started vt; W=$(cat $D/jg/b1); A=$E/internal/dispatch
many jb $W $S:store_test $S:store_generated_sql_test $S:store_table_classes_test $S:store_one_source_test $S/storetest:storetest_test $E/cmd/dispatch:dispatch_previous_schema_test $A/asof:asof_test $A/api/tests/projects:projects_test $A/api/tests/issuestate:issuestate_test
cat $D/jb.sum
