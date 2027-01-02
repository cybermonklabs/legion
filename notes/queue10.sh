#!/usr/bin/env bash
# usage: queue10.sh; the store suite at the deletions on #20221's next head, once queue9's runs have begun
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507; rm -f $D/w7r.{sum,out,log}
for _ in $(seq 1 700); do [ -f $D/l6f.out ] && break; sleep 5; done; started l6f
W=$(cat $D/w2c7); there $W scratch/INFRA-10507-w2-edit-queue
many w7r $W $S:store_test $S:store_generated_sql_test $S:store_table_classes_test $S:store_one_source_test $S/storetest:storetest_test $E:squawk_migrations $E/cmd/dispatch:dispatch_previous_schema_test; cat $D/w7r.sum
