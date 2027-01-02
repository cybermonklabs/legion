# usage: fastmerge.sh <tree of git merge-tree> <other commit> <subject> [path taken from the other side]...
set -eu
cd $TMPDIR/impl9/clone
T=$1; O=$(git rev-parse $2); S=$3; shift 3
export GIT_INDEX_FILE=$TMPDIR/impl9/merge.index; rm -f $GIT_INDEX_FILE
git read-tree $T
for p in "$@"; do git ls-tree $O -- "$p" | while read mode type blob rest; do git update-index --cacheinfo $mode,$blob,"$p"; done; done
for p in ${OURS:-}; do git ls-tree HEAD -- "$p" | while read mode type blob rest; do git update-index --cacheinfo $mode,$blob,"$p"; done; done
T2=$(git write-tree); rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
C=$(git commit-tree $T2 -p HEAD -p $O -m "$S" -m "Omp-Session: 01a2d44f-e458-78f8-a9c4-a94457b8a542
Legion-Role: implementer")
git read-tree -m -u HEAD $C
git update-ref HEAD $C
echo merged $C
