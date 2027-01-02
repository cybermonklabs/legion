#!/usr/bin/env bash
# usage: queue23.sh; on the join of jg/b2, what the long run on the broken join did not show
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
T=$E/internal/dispatch/api/tests; W=$(cat $D/jg/b2); rm -f $D/jc.{sum,out,log}
started rb
many jc $W $S:store_generated_sql_test $S:store_test_shard_29 $E/internal/dispatch/asof:asof_test $T/projects:projects_test $T/issuestate:issuestate_test
cat $D/jc.sum
