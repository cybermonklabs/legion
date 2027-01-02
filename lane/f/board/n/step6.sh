#!/bin/bash
# step6.sh: push #23048's approved head as a fast-forward, then join it with the group's tree on a scratch branch and run the 36 labels.
cd /legion/scratch/tmp/i10462
C=53d3db4f480d0e6f52d9beea7bdf2647448da62c; P=c992fe5ef7ff98efc54308b076ca66862eabf0d3; B=refs/heads/INFRA-10462/drop-live-legion; U=https://github.com/cybermonklabs/legion
[ "$(git -C jr.git cat-file commit $C | sed -n 's/^parent //p')" = $P ] || { echo "the parent of $C is not $P"; exit 1; }
git -C jr.git fetch -q --depth 3 --filter=blob:none --no-tags origin $C; echo "fetch $?"
git -C jr.git merge-base --is-ancestor $P $C; echo "ancestor $?"
git -C jr.git push origin $C:$B > /dev/shm/push3.out 2>&1; echo "push $?"; tail -1 /dev/shm/push3.out
git ls-remote $U $B | tee /dev/shm/push3.st
grep -q $C /dev/shm/push3.st || exit 1
FJ_MAIN=refs/train/check/g0102-5b-wip FJ_NAME=main python3 x/fastjoin3.py f/board/n/lg.join INFRA-10462/scratch-live-on-group f/board/n/lgjoin.py > /dev/shm/lg.out 2>&1; echo "join $?"; cut -c1-200 /dev/shm/lg.out | tail -18
G=$(tail -1 f/board/n/lg.join); [ $G = $C ] && exit 1
git -C jr.git ls-tree -r --name-only $G | grep -c legionbench
cp f/board/n/rv.txt f/board/n/lg.txt
for n in 1 2 3; do bash tools/runhead.sh $G INFRA-10462/scratch-live-on-group f/board/n/lg.txt f/board/n/lg.log > f/board/n/lg.out 2>&1; grep -qa "refused the Job" f/board/n/lg.log || break; sleep 20; done
cut -c1-260 f/board/n/lg.out | grep -v "usage:"
