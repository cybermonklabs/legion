# usage: w2commit.sh ; merges HEAD of the clone into the deletions (w2.head) from git objects, with the files of w2x/ laid over, and prints the commit
set -eu
cd $TMPDIR/impl9/clone; S=packages/envoy/internal/dispatch/store
H=${H:-$(git rev-parse HEAD)}; W=$(cat ../w2.head); T=$(git merge-tree --write-tree $W $H | head -1)
mkdir -p ../w2x/$S/migrations ../w2x/$S/testdata
git show $H:$S/testdata/standing_tables.txt > ../w2x/$S/testdata/standing_tables.txt
git show $T:$S/sqlfunctions_generated.go | grep -v '"server_process_last_facts_kept"\|"comment_fallback_copies_row_security_stamp"\|"event_write_ids_row_security_stamp"' > ../w2x/$S/sqlfunctions_generated.go
cp ../w2p/$S/migrations/20270102060002* ../w2x/$S/migrations/
cp ../w2_f3.sql ../w2x/$S/migrations/20270102060003_drop_comment_fallback_copies.up.sql
OLD=2027010206000 NEW=${NEW:-2027010208000}
for f in $(git grep -l "$OLD[1-6]" $T -- packages/envoy ':!*/migrations/*' | sed 's/^[^:]*://'); do [ -f ../w2x/$f ] || { mkdir -p ../w2x/$(dirname $f); git show $T:$f > ../w2x/$f; }; sed -i "s/$OLD\([1-6]\)/$NEW\1/g" ../w2x/$f; echo "renumbered in $f" >&2; done
gofmt -l $(find ../w2x -name '*.go')
export GIT_INDEX_FILE=$TMPDIR/impl9/w2.index; rm -f $GIT_INDEX_FILE; git read-tree $T
(cd ../w2x; find . -type f | sed 's#^\./##') | while read p; do git update-index --add --cacheinfo 100644,$(git hash-object -w ../w2x/$p),$p; done
git ls-files -s $S/migrations | grep "/$OLD[1-6]_" | while read m h s p; do git update-index --force-remove $p; git update-index --add --cacheinfo $m,$h,$(echo $p | sed "s#/$OLD\([1-6]\)_#/$NEW\1_#"); done
N=$(git write-tree)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
P="-p $W"; git merge-base --is-ancestor $H $W || P="$P -p $H"
c=$(git commit-tree $N $P -m "${1:-Merge unused-writes}" -m "Omp-Session: 01a2d44f-e458-78f8-a9c4-a94457b8a542
Legion-Role: implementer"); echo $c > ../w2.head; echo $c; git diff --stat $W $c | tail -25
