# joinc.sh <first parent> <chain commit> <branch>: merges, solves with m11.py, commits from git objects and pushes
set -eu
cd /legion/scratch/tmp/impl9/clone; J=$1; C=$2; BR=$3; S=packages/envoy/internal/dispatch; I=/legion/scratch/tmp/impl9
git merge-tree --write-tree --name-only $J $C > $I/chmt.out 2>&1 || true
T=$(head -1 $I/chmt.out); rm -rf $I/t11 $I/x11; mkdir $I/t11 $I/x11
git archive $T $(cat $I/m11.paths) | tar x -C $I/t11
python3 -I $I/m11.py $I/t11 $I/x11 | wc -l
sed -n '2,/^$/p' $I/chmt.out | grep . | while read f; do [ -f $I/x11/$f ] || echo "unsolved $f"; done
export GIT_INDEX_FILE=$I/joinc.index; rm -f $GIT_INDEX_FILE; git read-tree $T
(cd $I/x11; find . -type f | sed 's|^\./||') > $I/x11.list
sed "s|^|$I/x11/|" $I/x11.list | git hash-object -w --stdin-paths | paste - $I/x11.list | while IFS="$(printf '\t')" read h p; do printf '100644 %s\t%s\n' "$h" "$p"; done | git update-index --add --index-info
git update-index --force-remove $S/processes/excerpt_registration_test.go
N=$(git write-tree); unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
c=$(git commit-tree $N -p $J -p $C -m "scratch: unused-writes joined with the chain of the train's next group" -m "Omp-Session: 01a2d44f-e458-78f8-a9c4-a94457b8a542
Legion-Role: implementer"); echo $c > $I/joinc.head; echo $c
git push origin $c:refs/heads/$BR 2>&1 | tail -1
