# w4.sh <commit>: joins <commit> (main with #20579, or #20579's head as a rehearsal) into #22375; one known conflict; pushes nothing
W=/legion/scratch/tmp/me2; mkdir -p $W/w4; cd /legion/scratch/tmp/clones/me || exit 1; export GIT_NO_LAZY_FETCH=1; unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
M=5ac3edac70451cf1221901f1f3fbb5cb651053ad; F=packages/envoy-client/src/__tests__/dispatch-launcher-managed-identity.test.ts; X=$1
git cat-file -e $X 2>/dev/null || flock -w 3000 /legion/scratch/tmp/git.lock timeout 900 git fetch -q --no-tags --no-write-fetch-head https://github.com/cybermonklabs/legion $X || { echo "fetch of $X failed"; exit 1; }
B=$(git merge-base $M $X); echo "base $B"; bash /legion/scratch/tmp/waiting/blobs.sh $B $X $B $M
git merge-tree --write-tree --name-only $M $X > $W/w4/tree 2>&1; grep -E '^CONFLICT|fatal|^error' $W/w4/tree | cut -c1-200
T=$(sed -n 1p $W/w4/tree)
if grep -q '^CONFLICT' $W/w4/tree; then
  [ "$(grep -c '^CONFLICT' $W/w4/tree)" = 1 ] && grep -q "^CONFLICT (content).*$F" $W/w4/tree || { echo "other conflicts than the known one: stop"; exit 1; }
  git show $X:$F > $W/w4/t.ts && patch -s $W/w4/t.ts /legion/scratch/tmp/waiting/p22375.patch || { echo "the patch does not fit: stop"; exit 1; }
  b=$(git hash-object -w $W/w4/t.ts); export GIT_INDEX_FILE=$W/w4/index; git read-tree $T && git update-index --cacheinfo "100644,$b,$F" && T=$(git write-tree --missing-ok) || exit 1; unset GIT_INDEX_FILE
else echo "no conflict: read the launcher test by hand"; fi
N=$(git commit-tree $T -p $M -p $X -F - <<E
Merge main at ${X:0:12} into the whoami and spec-source reads of the dispatch command

The launcher test reads a comment where it read a message, and its stand-in
answers GET /api/v2/me, which the command asks here.

Omp-Session: 01a2ca0f-7bde-76e7-9caa-5bbb6b734205
Legion-Role: implementer
E
) || exit 1; echo "join $N"; echo $N > $W/w4.head
echo "== what the join adds to both sides"; git show --remerge-diff --format= $N | cut -c1-200
echo "== old whoami calls in the client and the plugins"; git grep -nE '"/api/v1/whoami"|"v1", "whoami"' $N -- packages/envoy-client/src packages/claude-envoy packages/pi-envoy packages/pi-shared plugins | cut -c42-240
echo "w4.sh ends"
