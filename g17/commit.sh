# commit.sh <message file> [<parent>...]: commits the index of $TMPDIR/join/legion, and pushes the trial
set -eu
cd $TMPDIR/join/legion; m=$1; shift
git add -A
T=$(git write-tree); P=(); for p in "$@"; do P+=(-p "$p"); done
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
C=$(git commit-tree $T "${P[@]}" -F $m)
git push https://github.com/cybermonklabs/legion $C:refs/heads/legion/INFRA-10519.trial-17696b 2>&1 | tail -3
git update-ref refs/heads/trial-17696 $C
echo $C > $TMPDIR/rec/g17/head; echo "COMMIT $C"
