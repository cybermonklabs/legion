#!/usr/bin/env bash
# usage: queue6.sh; once queue5's runs are started: the control of #22573, then (after the wide run has ended) nothing else
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507; rm -f $D/l6k.{sum,out,log}
started l6; K=$(cat $D/l6k.c); there $K scratch/INFRA-10507-lock-form-directory-control
named l6k $K 'TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce'; cat $D/l6k.sum; grep -aE '_test.go:[0-9]+: ' $D/l6k.log | cut -c1-400 | head
