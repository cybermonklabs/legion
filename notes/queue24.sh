#!/usr/bin/env bash
# usage: queue24.sh; the join with the three repairs (jg/b3): the whole store suite and what the broken join did not show
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
T=$E/internal/dispatch/api/tests; W=$(cat $D/jg/b2); cd $D/jg; rm -f b3 $D/jd.{sum,out,log}
python3 -I fix3.py $W || exit 1
bash $D/bin/mk.sh $W fix3.tsv msg3 $W > b3; [ -s b3 ] || { echo "no commit"; exit 1; }
N=$(cat b3); echo "commit $N"; git --git-dir=$G diff --stat $W $N | cut -c1-150; git --git-dir=$G diff $W $N -- docs packages/envoy/internal | grep '^[-+]' | cut -c1-240
there $N scratch/INFRA-10507-floor-drops-on-g0102-5b
cd /legion/workspaces/cybermonklabs/legion/infra-10507
started vu
many jd $N $S:store_test $S:store_generated_sql_test $S:store_table_classes_test $S:store_one_source_test $S/storetest:storetest_test $E/cmd/dispatch:dispatch_previous_schema_test $E/internal/dispatch/asof:asof_test $T/projects:projects_test $T/issuestate:issuestate_test //:changelog_fragments_test //:gazelle_test $E:edited_migrations //docs/site:build
cat $D/jd.sum
