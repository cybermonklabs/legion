#!/bin/bash
# step5.sh: the two controls of the live sight test name both guards; the full list on that commit, and a break of both guards.
cd /legion/scratch/tmp/i10462
J=c992fe5ef7ff98efc54308b076ca66862eabf0d3
C=$(python3 f/board/n/cej.py jr.git $J f/board/n/rw.py "test(dispatch): two controls of the live sight tests name both guards

A reader without the project is refused by the hub, and by row security when the hub's check is gone.")
echo "commit $C"; [ ${#C} = 40 ] || exit 1
X=$(python3 f/board/n/cej.py jr.git $C f/board/n/rwb.py "scratch: holdSubsLocked refuses nobody and each view reads on the system pool")
echo "break $X"; [ ${#X} = 40 ] || exit 1
git -C jr.git push -q origin $C:refs/heads/INFRA-10462/scratch-live 2>/dev/null; echo "push $?"
git -C jr.git push -q -f origin $X:refs/heads/INFRA-10462/scratch-live-break2 2>/dev/null; echo "push $?"
echo $C >> f/board/live.join
echo //packages/envoy/internal/dispatch/api/tests/sight:live_visibility_test > f/board/n/rwb.txt; cp f/board/n/rv.txt f/board/n/rw.txt
go() { for n in 1 2 3; do bash tools/runhead.sh $2 INFRA-10462/$3 f/board/n/$1.txt f/board/n/$1.log > f/board/n/$1.out 2>&1; grep -qa "refused the Job" f/board/n/$1.log || break; sleep 20; done; }
go rw $C scratch-live & go rwb $X scratch-live-break2 &
wait
for k in rw rwb; do echo "== $k"; cut -c1-260 f/board/n/$k.out | grep -v "usage:"; done > /dev/shm/rw.out
echo END >> /dev/shm/rw.out
