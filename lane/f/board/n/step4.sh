#!/bin/bash
# step4.sh: the reviewer's points on the joined live branch, a scratch break of two rules, and the runs of both.
cd /legion/scratch/tmp/i10462
J=b651fc4fd8d5e1fdcc21393336dac0621e4eb07a; P=//packages/envoy/internal/dispatch/api/tests
C=$(python3 f/board/n/cej.py jr.git $J f/board/n/rv.py "test(dispatch): a failed read of an issue's live view is tried again, and the loader of the Legion measurements goes

The live board's test held the second read, so an issue's view gets a test of its own. Only the script that timed the live board called the loader, and the script is gone.")
echo "commit $C"; [ ${#C} = 40 ] || exit 1
git -C jr.git cat-file blob $C:packages/envoy/internal/dispatch/api/tests/delivery/delivery_live_hub_events_test.go > /dev/shm/evt2.go; echo "gofmt: $(gofmt -l /dev/shm/evt2.go 2>&1)"
X=$(python3 f/board/n/cej.py jr.git $C f/board/n/rvb.py "scratch: holdSubsLocked refuses nobody and a failed read is not tried again")
echo "break $X"; [ ${#X} = 40 ] || exit 1
echo $C >> f/board/live.join; echo $X > f/board/n/rvb.head
git -C jr.git push -q -f origin $C:refs/heads/INFRA-10462/scratch-live; echo "push $?"
git -C jr.git push -q -f origin $X:refs/heads/INFRA-10462/scratch-live-break; echo "push $?"
git -C jr.git diff --stat=160 $J $C | tail -17
python3 tools/targets.py jr.git $C delivery legion sight > /tmp/tp.live
grep -E "^$P/(delivery|legion):" /tmp/tp.live > f/board/n/rt.txt
{ grep -v legionbench f/board/n/la.txt; cat f/board/n/rt.txt; echo $P/sight:live_visibility_test; } | sort -u > f/board/n/rv.txt
{ grep "/delivery:" f/board/n/rt.txt; echo $P/sight:live_visibility_test; } | sort -u > f/board/n/rvb.txt
wc -l f/board/n/rv.txt f/board/n/rvb.txt
git -C jr.git cat-file blob $C:packages/envoy/checks/subject-order/BUILD.bazel | grep -n "name = " | head -12
go() { for n in 1 2 3; do bash tools/runhead.sh $2 INFRA-10462/$3 f/board/n/$1.txt f/board/n/$1.log > f/board/n/$1.out 2>&1; grep -qa "refused the Job" f/board/n/$1.log || break; sleep 20; done; }
go rv $C scratch-live & go rvb $X scratch-live-break &
wait
for k in rv rvb; do echo "== $k"; cut -c1-260 f/board/n/$k.out | grep -v "usage:"; done > /dev/shm/rv.out
echo END >> /dev/shm/rv.out
