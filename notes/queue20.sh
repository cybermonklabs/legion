#!/usr/bin/env bash
# usage: queue20.sh; the join on g0102-5b with the list in a file of the shipped build: both vets, gazelle and the class tests
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507; rm -f $D/vu.{sum,out,log}
W=$(cat $D/jg/b2); there $W scratch/INFRA-10507-floor-drops-on-g0102-5b
many vu $W $E:go_vet_linux $E:go_vet_darwin //:gazelle_test
cat $D/vu.sum
