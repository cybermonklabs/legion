# fastjoin.sh <head> [path=file ...] : join refs/remotes/origin/main onto <head> with git plumbing; a path with an empty file is removed.
# Prints the conflicts that are left, or the commit.
set -u
G=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir); H=$1; shift
M=${MAIN:-$(git --git-dir=$G rev-parse refs/remotes/origin/main)}
git --git-dir=$G merge-tree --write-tree --name-only $H $M > $TMPDIR/rec/fj.txt; T=$(head -1 $TMPDIR/rec/fj.txt); sed -n '2,/^$/p' $TMPDIR/rec/fj.txt | grep . | sort > $TMPDIR/rec/fj-left.txt
export GIT_INDEX_FILE=$TMPDIR/rec/fj.index; rm -f $GIT_INDEX_FILE; git --git-dir=$G read-tree $T
for a in "$@"; do p=${a%%=*}; f=${a#*=}
  if [ -z "$f" ]; then git --git-dir=$G update-index --force-remove -- "$p"; else git --git-dir=$G update-index --add --cacheinfo 100644,$(git --git-dir=$G hash-object -w "$f"),"$p"; fi
  grep -vxF -- "$p" $TMPDIR/rec/fj-left.txt > $TMPDIR/rec/fj-left2.txt; mv $TMPDIR/rec/fj-left2.txt $TMPDIR/rec/fj-left.txt
done
if [ -s $TMPDIR/rec/fj-left.txt ]; then echo "CONFLICTS with $M:"; cat $TMPDIR/rec/fj-left.txt; exit 2; fi
N=$(git --git-dir=$G write-tree)
export GIT_AUTHOR_NAME="$(git --git-dir=$G log -1 --format=%an $H)" GIT_AUTHOR_EMAIL="$(git --git-dir=$G log -1 --format=%ae $H)"
export GIT_COMMITTER_NAME="$(git --git-dir=$G log -1 --format=%cn $H)" GIT_COMMITTER_EMAIL="$(git --git-dir=$G log -1 --format=%ce $H)"
C=$(printf 'merge main into the release without the delivery record (INFRA-10519)\n\nOmp-Session: 01a2cfc4-bd68-7cf8-9a3a-c2d063a5049b\nLegion-Role: implementer\n' | git --git-dir=$G commit-tree $N -p $H -p $M)
echo $C > $TMPDIR/rec/next-head.txt; echo $M > $TMPDIR/rec/next-main.txt; echo "$C joins $M"
