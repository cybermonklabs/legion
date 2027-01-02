#!/bin/bash
# usage: merge_real.sh <tree with conflicts> <message file> <ref> <dir with solved files> <parent1> <parent2> <path...>
set -euo pipefail
tree=$1 msg=$2 ref=$3 dir=$4 p1=$5 p2=$6; shift 6
export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_INDEX_FILE=$TMPDIR/rs/index.$$ GIT_WORK_TREE=$dir
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
cd "$dir"
git read-tree "$tree"
printf '%s\n' "$@" | git update-index --add --remove --stdin
t=$(git write-tree); rm -f "$GIT_INDEX_FILE"
c=$(git commit-tree "$t" -p "$p1" -p "$p2" -F "$msg")
git push ${FORCE:-} origin "$c:refs/heads/$ref" 2>&1 | tail -2
echo "$c"
