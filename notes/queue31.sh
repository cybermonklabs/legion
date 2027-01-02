#!/usr/bin/env bash
# usage: queue31.sh; projects_test at #20221's head (run prj)
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"; rm -f $D/prj.{sum,out,log}
many prj b3cf728975fd86983fda014a09c22afccc70b6c1 $E/internal/dispatch/api/tests/projects:projects_test
cut -c1-240 $D/prj.sum
