#!/usr/bin/env bash
# usage: queue18.sh; #20221's head joined with the final group g0102-5b: both vets and the quick checks of files
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507; rm -f $D/vt.{sum,out,log}
W=$(cat $D/jg/b1); there $W scratch/INFRA-10507-floor-drops-on-g0102-5b
touch $D/jg/pushed5b
many vt $W $E:go_vet_linux $E:go_vet_darwin //:gazelle_test //:changelog_fragments_test $E:squawk_migrations $E:edited_migrations
cat $D/vt.sum
