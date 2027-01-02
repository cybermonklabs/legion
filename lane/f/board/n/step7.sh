#!/bin/bash
# step7.sh: join drop-board with #23048's head, name the third guard in two notes, push, and run the small lists and a break of the three guards.
cd /legion/scratch/tmp/i10462
L=53d3db4f480d0e6f52d9beea7bdf2647448da62c; B=INFRA-10462/drop-board; S=//packages/envoy/internal/dispatch/api/tests
FJ_MAIN=$L FJ_NAME=INFRA-10462/drop-live-legion python3 x/fastjoin3.py f/board/n/b6.join INFRA-10462/scratch-board - > /dev/shm/b6.out 2>&1; echo "join $?"; tail -3 /dev/shm/b6.out | cut -c1-200
J=$(tail -1 f/board/n/b6.join); [ $J = a4629ee1dcf481220db67f46fda442ac144d3af0 ] && exit 1
C=$(python3 f/board/n/cej.py jr.git $J f/board/n/bn.py "test(dispatch): two controls of the live sight tests name the issue read's own refusal too")
echo "commit $C"; [ ${#C} = 40 ] || exit 1
X=$(python3 f/board/n/cej.py jr.git $C f/board/n/bnb.py "scratch: none of the three guards of an issue's live view refuses a reader")
echo "break $X"; [ ${#X} = 40 ] || exit 1
git -C jr.git push -q origin $C:refs/heads/$B 2> /dev/shm/b7.push; echo "push $?"; git ls-remote https://github.com/cybermonklabs/legion refs/heads/$B
git -C jr.git push -q -f origin $X:refs/heads/INFRA-10462/scratch-board-y3 2>/dev/null; echo "push $?"
echo $C >> f/board/n/p3.head; echo 709c2b48aa4b1797abe9c492c5d688bf7459c6b6 >> f/board/n/p3.head.main
grep -v legionbench f/board/n/pa.txt > f/board/n/w1.txt
cp f/board/n/pb.txt f/board/n/w2.txt; cp f/board/n/pc.txt f/board/n/w3.txt
{ grep "sight:sight_walk_\|sight:limited_walk_" f/board/n/pe.txt; cat f/board/n/u1.txt; } | sort -u > f/board/n/w4.txt
cat f/board/n/u3.txt f/board/n/u4.txt | sort -u > f/board/n/w5.txt
echo $S/sight:live_visibility_test > f/board/n/w6.txt
wc -l f/board/n/w[1-6].txt
go() { for n in 1 2 3; do bash tools/runhead.sh $2 $3 f/board/n/w$1.txt f/board/n/w.$1.log > f/board/n/w.$1.out 2>&1; grep -qa "refused the Job" f/board/n/w.$1.log || break; sleep 20; done; }
for k in 1 2 3 4 5; do go $k $C $B & done; go 6 $X INFRA-10462/scratch-board-y3 &
wait
for k in 1 2 3 4 5 6; do echo "== $k"; cut -c1-230 f/board/n/w.$k.out | grep -v "usage:\|^RUN"; done
