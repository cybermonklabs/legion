# w2g5.sh: the deletions (w2.head) merged with the join (g5b.head), from w2mt.out's tree, w2y/ and w2y.gone; prints the commit
set -eu
cd /legion/scratch/tmp/impl9/clone; S=packages/envoy/internal/dispatch/store
T=$(head -1 ../w2mt.out); W=526e9c01500c2ffbbb923366f8fc35479b3da4e2; J=$(cat ../g5b2.head)
git show $J:$S/testdata/standing_tables.txt > ../w2y/$S/testdata/standing_tables.txt
git show $T:$S/sqlfunctions_generated.go | grep -v '"server_process_last_facts_kept"\|"comment_fallback_copies_row_security_stamp"\|"event_write_ids_row_security_stamp"' > ../w2y/$S/sqlfunctions_generated.go
git show $J:$S/key_fill_fixtures_test.go | python3 -I -c '
import sys,re; t=sys.stdin.read(); n=re.subn(r"fixture\.clear = fmt\.Sprintf\(`delete from public\.issues_never_appended held [^\n]*", "fixture.clear = `delete from public.issues_never_appended`", t); assert n[1]==1; sys.stdout.write(n[0])' > ../w2y/$S/key_fill_fixtures_test.go
gofmt -w $(find ../w2y -name '*.go')
export GIT_INDEX_FILE=/legion/scratch/tmp/impl9/w2.index; rm -f $GIT_INDEX_FILE; git read-tree $T
while read p; do git update-index --force-remove "$p"; done < ../w2y.gone
(cd ../w2y; find . -type f | sed 's#^\./##') | while read p; do git update-index --add --cacheinfo 100644,$(git hash-object -w ../w2y/$p),$p; done
N=$(git write-tree); unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
c=$(git commit-tree $N -p $W -p $J -m "Merge the joined unused-writes; the tables leave the key fill with second-wave" -m "Omp-Session: 01a2d44f-e458-78f8-a9c4-a94457b8a542
Legion-Role: implementer"); echo $c > ../w2g5.head; echo $c; git grep -n '^<<<<<<< \|^>>>>>>> ' $c -- packages/envoy/internal/dispatch | head; git diff --stat=150 $J $c | tail -60
