# childc.sh <parent> <subject> <path>...: a commit on <parent> that takes each path from g5x/, without the checkout; prints it
cd /legion/scratch/tmp/impl9/clone; p=$1; s=$2; shift 2; export GIT_INDEX_FILE=/legion/scratch/tmp/impl9/child.index; rm -f $GIT_INDEX_FILE*
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
git read-tree $p || exit 1
for f in "$@"; do git update-index --add --cacheinfo 100644,$(git hash-object -w ../g5x/$f),$f || exit 1; done
git commit-tree $(git write-tree) -p $p -m "$s" -m "Omp-Session: 01a2d44f-e458-78f8-a9c4-a94457b8a542
Legion-Role: implementer"
