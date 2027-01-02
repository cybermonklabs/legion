#!/usr/bin/env bash
# usage: queue29.sh; the repair for tables that a server dropped (run eis) and its control (run eisc)
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
A=$(cat $D/jg/lv/e1); C=$(cat $D/jg/lv/e1c); rm -f $D/eis.{sum,out,log} $D/eisc.{sum,out,log}
there $A scratch/INFRA-10507-w2-server-dropped-steps; there $C scratch/INFRA-10507-w2-server-dropped-steps-control
T='TestTheKeyFillEndsWheneverItsTablesAreRetired|TestAnEarlierReleasesKeyFillPassesOverTheDroppedMarks|TestTheKeyFillLeaves.*|TestAKeyFill.*Leav.*|Test.*ThreadFollows.*|Test.*KeptDecisions.*'
named eis $A "$T" & started eis; named eisc $C 'TestTheKeyFillEndsWheneverItsTablesAreRetired' & wait
for n in eis eisc; do echo "== $n"; cut -c1-300 $D/$n.sum; done
