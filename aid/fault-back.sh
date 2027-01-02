#!/bin/bash
# fault-back.sh <commit> <branch>: commits "open the new side without the last copy" on top and pushes it
set -e
F=packages/envoy/internal/rolemove/steps.go; X=$(mktemp -u $TMPDIR/idx.XXXX); export GIT_INDEX_FILE=$X
git read-tree $1
N=$(git show $1:$F | grep -c 'plan := slices.Concat(diff.ends, diff.notices, diff.copies, diff.deletes, diff.holders)'); [ "$N" = 1 ]
B=$(git show $1:$F | sed 's/plan := slices.Concat(diff.ends, diff.notices, diff.copies, diff.deletes, diff.holders)/plan := slices.Concat(diff.ends, diff.notices, map[bool][]Action{true: diff.copies}[there == rolelease.SideService], diff.deletes, diff.holders)/' | git hash-object -w --stdin)
git update-index --cacheinfo 100644,$B,$F; T=$(git write-tree); rm -f $X; unset GIT_INDEX_FILE
C=$(git commit-tree $T -p $1 -m 'test(envoy): a control, not to merge: the mover opens the listeners'\'' side without the last copy (INFRA-8535)

Legion-Role: implementer
Omp-Session: 01a2cfd8-d4d3-767f-b520-6ec80d914696')
git diff $1 $C | grep '^[-+]'; timeout 100 git push origin $C:refs/heads/$2 2>&1 | tail -1; echo $C
