#!/bin/bash
# step1.sh: push the repair of the live part, start its jobs, then do the same for the board's branch.
cd /legion/scratch/tmp/i10462
C=f7cdc74d9fda06cecf6800603816d3a4761af43f
M="test(dispatch): no program test opens the live view that ended

The event tests time the live feed and the outbox. An event of an issue changes no live view now."
git -C jr.git push -q origin $C:refs/heads/INFRA-10462/drop-live-legion && echo $C >> f/board/n/live.head
echo "live pushed $?"
W=//packages/envoy/cmd/dispatch
printf '%s\n' $W:dispatch_event_wakes_test $W:dispatch_event_wakes_load_test > f/board/n/lw.txt
grep "cmd/dispatch:dispatch_test_shard" f/board/n/pe.txt > f/board/n/lsh.txt
split -n l/2 -d f/board/n/lsh.txt f/board/n/lsh_
mv f/board/n/lsh_00 f/board/n/ls0.txt
mv f/board/n/lsh_01 f/board/n/ls1.txt
wc -l f/board/n/lw.txt f/board/n/ls0.txt f/board/n/ls1.txt
go() {
  for n in 1 2 3; do
    bash tools/runhead.sh $C INFRA-10462/drop-live-legion f/board/n/l$1.txt f/board/n/live4.$1.log > f/board/n/live4.$1.out 2>&1
    grep -qa "refused the Job" f/board/n/live4.$1.log || break
    sleep 20
  done
}
for k in a b c w s0 s1; do go $k & done
B=$(tail -1 f/board/n/p3.head)
D=$(python3 f/board/n/cej.py jr.git $B f/board/n/wakes_board.py "$M")
echo "board $D"
[ ${#D} = 40 ] && git -C jr.git push -q origin $D:refs/heads/INFRA-10462/drop-board && echo $D >> f/board/n/p3.head
echo "board pushed $?"
wait
for k in a b c w s0 s1; do echo "== $k"; cut -c1-260 f/board/n/live4.$k.out | grep -v "usage:"; done > /dev/shm/live4.out
echo END >> /dev/shm/live4.out
