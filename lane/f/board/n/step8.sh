#!/bin/bash
# step8.sh: join #23048's head with the group's newest tree on a scratch branch, and run the 36 labels.
cd /legion/scratch/tmp/i10462
FJ_MAIN=refs/train/check/g0102-5b-wip2 FJ_NAME=main python3 x/fastjoin3.py f/board/n/lg2.join INFRA-10462/scratch-live-on-group2 f/board/n/lgjoin.py > /dev/shm/lg.out 2>&1; echo "join $?"; tail -3 /dev/shm/lg.out | cut -c1-200
G=$(tail -1 f/board/n/lg2.join); [ $G = 53d3db4f480d0e6f52d9beea7bdf2647448da62c ] && exit 1
( python3 f/board/n/treegrep.py $G 'GoingMutationKeyForTest|DeliverySubscriptionReaderEpochForTest|legionbench' packages/envoy bazel > /dev/shm/lgu.txt 2>&1; echo "uses: $(grep -v changes.json /dev/shm/lgu.txt | cut -c1-170)" ) &
for n in 1 2 3; do bash tools/runhead.sh $G INFRA-10462/scratch-live-on-group2 f/board/n/lg.txt f/board/n/lg2.log > f/board/n/lg2.out 2>&1; grep -qa "refused the Job" f/board/n/lg2.log || break; sleep 20; done
wait; cut -c1-260 f/board/n/lg2.out | grep -v "usage:"
