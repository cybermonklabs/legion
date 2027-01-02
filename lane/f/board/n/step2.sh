#!/bin/bash
# step2.sh: commit the repair of the sight walk's deal on the board's branch, push it and run what it touches.
cd /legion/scratch/tmp/i10462
B=$(tail -1 f/board/n/p3.head)
C=$(python3 f/board/n/cej.py jr.git $B f/board/n/deal.py "test(dispatch): part 2 of the sight walk holds a row that a project's own daemon is shown

Without the board's rows, that part compared no call.")
echo "board $C on $B"
[ ${#C} = 40 ] || exit 1
git -C jr.git push -q origin $C:refs/heads/INFRA-10462/drop-board && echo $C >> f/board/n/p3.head
echo "pushed $?"
S=//packages/envoy/internal/dispatch/api/tests
W=//packages/envoy/cmd/dispatch
printf '%s\n' $S/sight:sight_walk_1_test $S/sight:sight_walk_2_test $S/sight:limited_walk_1_test $S/sight:limited_walk_2_test $S/sight:no_database_test $S/sight:sight_test_shard_1 > f/board/n/u1.txt
cp f/board/n/qa.txt f/board/n/u2.txt
printf '%s\n' $W:dispatch_event_wakes_test $W:dispatch_event_wakes_load_test $W:dispatch_twobuild_same_test > f/board/n/u3.txt
grep "api/tests/\(issues\|projects\|access\):" f/board/n/pd.txt > f/board/n/u4.txt
wc -l f/board/n/u?.txt
go() {
  for n in 1 2 3; do
    bash tools/runhead.sh $C INFRA-10462/drop-board f/board/n/u$1.txt f/board/n/u.$1.log > f/board/n/u.$1.out 2>&1
    grep -qa "refused the Job" f/board/n/u.$1.log || break
    sleep 20
  done
}
for k in 1 2 3 4; do go $k & done
wait
for k in 1 2 3 4; do echo "== $k"; cut -c1-260 f/board/n/u.$k.out | grep -v "usage:"; done > /dev/shm/u.out
echo END >> /dev/shm/u.out
