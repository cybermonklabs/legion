#!/bin/bash
# step3.sh: two scratch commits that break what the moved tests hold, and their runs.
cd /legion/scratch/tmp/i10462
H=a4629ee1dcf481220db67f46fda442ac144d3af0
S=//packages/envoy/internal/dispatch/api/tests
printf '%s\n' $S/legion:legion_test_shard_1 $S/legion:legion_test_shard_2 $S/issues:no_database_test > f/board/n/z3.txt
printf '%s\n' $S/legion:legion_test_shard_1 $S/legion:legion_test_shard_2 > f/board/n/z4.txt
for z in z3 z4; do
  C=$(python3 f/board/n/cej.py jr.git $H f/board/n/$z.py "scratch: the breaks $z of an issue's Legion read")
  echo "$z $C"
  [ ${#C} = 40 ] || continue
  git -C jr.git push -q -f origin $C:refs/heads/INFRA-10462/scratch-board-$z; echo "push $?"
  ( for n in 1 2 3; do bash tools/runhead.sh $C INFRA-10462/scratch-board-$z f/board/n/$z.txt f/board/n/z.$z.log > f/board/n/z.$z.out 2>&1; grep -qa "refused the Job" f/board/n/z.$z.log || break; sleep 20; done ) &
done
wait
for z in z3 z4; do echo "== $z"; cut -c1-260 f/board/n/z.$z.out | grep -v "usage:"; done > /dev/shm/z.out
echo END >> /dev/shm/z.out
