#!/usr/bin/env bash
# usage: queue25.sh; store_generated_sql_test alone on the join (gj) and on the revert (gr), because it runs out of time beside the store suite
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
rm -f $D/g{j,r}.{sum,out,log}; cd /legion/workspaces/cybermonklabs/legion/infra-10507
many gj $(cat $D/jg/b2) $S:store_generated_sql_test
many gr $(cat $D/rv/r1) $S:store_generated_sql_test
for n in gj gr; do echo "== $n"; cut -c1-260 $D/$n.sum; done
