# mergeboth.sh REF OURS THEIRS MSG: a merge commit at refs/keep/REF, where each conflict in a listed file keeps both sides
cd /legion/scratch/tmp/impl/judge-prog; G="git -C ../w-lossj"; ref=$1 ours=$2 theirs=$3 msg=$4
$G merge-tree --write-tree --name-only $ours $theirs > p7/merge-$ref.txt; tree=$(head -1 p7/merge-$ref.txt)
files=$(sed -n '2,/^$/p' p7/merge-$ref.txt | grep .); echo "conflicts: ${files:-none}"
if [ -n "$files" ] && grep '^CONFLICT' p7/merge-$ref.txt | grep -v '^CONFLICT (content)'; then echo "a conflict of another kind"; exit 1; fi
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_INDEX_FILE=$PWD/p7/index-$ref; rm -f $GIT_INDEX_FILE; $G read-tree $tree
for f in $files; do
  blob=$($G show $tree:$f | python3 -I tools/bothsides.py | $G hash-object -w --no-filters --stdin); $G update-index --cacheinfo 100644,$blob,$f
  echo "== $f"; $G show $tree:$f | grep -c '^<<<<<<< '
done
tree=$($G write-tree --missing-ok); c=$($G commit-tree $tree -p $ours -p $theirs -m "$msg" -m "$(printf 'Legion-Role: implementer\nOmp-Session: 01a2b865-3517-7e94-9c3c-86325a5224dd')"); $G update-ref refs/keep/$ref $c; echo "$ref $c"
