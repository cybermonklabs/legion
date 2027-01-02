#!/usr/bin/env bash
# usage: queue26.sh; the leaving migration of jg/lv/l1: push and checks (run lvt)
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
L=$(cat $D/jg/lv/l1); rm -f $D/lvt.{sum,out,log}
git --git-dir=$G diff --stat $(cat $D/jg/b2) $L | cut -c1-150
there $L scratch/INFRA-10507-w2-leave-key-fill
cd /legion/workspaces/cybermonklabs/legion/infra-10507
many lvt $L $E:go_vet_linux $E:go_vet_darwin //:gazelle_test //:changelog_fragments_test $E:squawk_migrations $E:edited_migrations $S:store_test $S:store_table_classes_test $S:store_one_source_test $S/storetest:storetest_test
cut -c1-260 $D/lvt.sum
