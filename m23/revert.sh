# revert.sh <commit that holds the change> <commit before it>: takes the change's program back on top of it; each of its up migrations stays, emptied
set -eu
M=/legion/scratch/tmp/m23; cd /legion/repos/github.com/cybermonklabs/legion; C=$(git rev-parse $1^{commit}); W=$(git rev-parse $2^{commit}); MG=packages/envoy/internal/dispatch/store/migrations
export GIT_INDEX_FILE=$M/indexv; rm -f $GIT_INDEX_FILE; git read-tree $W; n=0
git diff --diff-filter=MDRT --name-status $W $C -- $MG | grep . && { echo "the change edits or removes an older migration: decide by hand"; exit 7; }
for f in $(git diff --diff-filter=A --name-only $W $C -- $MG); do
  case $f in
  *.up.sql) b=$(printf -- '-- replaces: %s sha256:%s\n-- Taken back before it ran in production. A database that ran the first text keeps what it did.\nselect 1;\n' "${f##*/}" "$(git cat-file blob $C:$f | sha256sum | cut -d' ' -f1)" | git hash-object -w --stdin); n=$((n+1)) ;;
  *) b=$(git rev-parse $C:$f) ;;
  esac
  git update-index --add --cacheinfo 100644,$b,$f
done
if [ -s $M/revert.fragment.yaml ]; then git update-index --add --cacheinfo 100644,$(git hash-object -w $M/revert.fragment.yaml),packages/envoy/.changes/unreleased/INFRA-10507-one-reference-queue-back-Changed-20270102-130000.yaml; fi
T=$(git write-tree); unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
K=$(git commit-tree $T -p $C -F $M/msgrevert); [ ${#K} = 40 ]; echo $K > $M/headrevert; echo "revert $K, $n files emptied"; echo "== against the commit before the change"; git diff --stat $W $K | tail -16
