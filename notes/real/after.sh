# after.sh <head> <name of the off-pod run>: commit the new baseline of that run on the scratch main and run the targets beside it
set -uo pipefail
head=$1; name=$2; R=$TMPDIR/after-$name; mkdir -p $R/files; cd $R/files
gcloud storage cat "$(grep -aoh 'gs://[^ ,"]*/artifacts.tar.gz' $TMPDIR/off/$name.log $TMPDIR/off/$name.out | tail -1)" | tar -xz
one=$(find . -name one.tar | head -1); mkdir -p $R/new; tar -xf $one -C $R/new
main=$(grep -ao "GitHub's main is [0-9a-f]\{40\}" $TMPDIR/off/$name.log | head -1 | awk '{print $4}')
cd $LEGION_WORKSPACE; git fetch -q origin main
tree=$(git merge-tree --write-tree $main $head) || { echo "the head conflicts with main"; exit 9; }
export GIT_INDEX_FILE=$TMPDIR/after.index; rm -f $GIT_INDEX_FILE; git read-tree $tree
(cd $R/new && find . -type f | cut -c3-) | while read -r f; do m=$(git ls-tree $tree -- "$f" | cut -c1-6); git update-index --add --cacheinfo ${m:-100644},$(git hash-object -w "$R/new/$f"),"$f"; echo "file $f" >&2; done
C=$(git commit-tree $(git write-tree) -p $head -p $main -m "trial: the next baseline of $head"); unset GIT_INDEX_FILE
git push -q -f origin $C:refs/heads/scratch-infra-10598-beside-round1 2>&1 | grep -v '^remote' || true
echo "$C" > $R/commit; echo "beside $C"
