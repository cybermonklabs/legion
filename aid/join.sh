#!/bin/bash
# join.sh <commit of the tests> <commit of a line> <branch>: merges both without a worktree, pushes the merge as that branch, prints it
set -e
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
M=$(git merge-tree --write-tree $2 $1); J=$(git commit-tree $M -p $2 -p $1 -m 'Merge the tests of the move into the line of the mover (INFRA-8535)

Legion-Role: implementer
Omp-Session: 01a2cfd8-d4d3-767f-b520-6ec80d914696'); git push -q origin $J:refs/heads/$3 2>/dev/null; echo $J
