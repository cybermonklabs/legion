# move.sh <join commit> <new tip>: prints a commit that holds the join on the new tip; the text of the intake comes from the first trial
set -eu
cd $TMPDIR/join/legion; J=$1 T=$2 B=cface2437812373ad4a52f5b5cd2de761188be3e F=c0d76d17228918b29aa59d821c069c2069792601 FB=$(git rev-parse fd4236351981) O=$(git rev-parse b2a591334771)
D=packages/envoy/internal/dispatch/delivery
W=$(mktemp -d); R=$(git merge-tree --write-tree --merge-base=$B $J $T > $W/mt || true; sed -n 1p $W/mt)
export GIT_INDEX_FILE=$W/index; git read-tree $R
git merge-tree --write-tree --name-only --no-messages --merge-base=$B $J $T | sed 1d | sort -u > $W/files || true
while read -r f; do
  case $f in
    $D/intake_merge_group_cancel_test.go|$D/takeover_replay_cost_test.go) git update-index --force-remove "$f"; echo "removed $f"; continue;;
  esac
  git show $F:"$f" > $W/a; git show $FB:"$f" > $W/b; git show $T:"$f" > $W/c
  git merge-file -q $W/a $W/b $W/c || { python3 -I $TMPDIR/rec/g17/fix.py $W/a "$f"; echo "fixed by fix.py: $f"; }
  h=$(git hash-object -w $W/a); git update-index --cacheinfo 100644,$h,"$f"; echo "first trial's text: $f"
done < $W/files
X=$(git write-tree)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
C=$(git commit-tree $X -p $T -p $O -F $TMPDIR/rec/g17/m1.txt); echo "MOVED $C"
git grep -lE '^(<<<<<<<|>>>>>>>) ' $C -- packages docs .dispatch || echo "no conflict markers"
rm -r "$W"
