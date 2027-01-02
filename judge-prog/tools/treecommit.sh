# treecommit.sh REF TREE DIR MSGFILE PARENT...: TREE with the files of DIR over it, as a commit at refs/keep/REF
cd /legion/scratch/tmp/impl/judge-prog; G="git -C ../w-lossj"; ref=$1 tree=$2 dir=$3 msg=$4; shift 4
export GIT_INDEX_FILE=$PWD/p8/index-$ref; rm -f $GIT_INDEX_FILE; $G read-tree $tree || exit 1
for f in $(cd $dir && find . -type f | sed 's#^\./##'); do
  h=$($G hash-object -w --no-filters $PWD/$dir/$f); m=$($G ls-files -s -- ":/$f" | cut -d' ' -f1 | head -1)
  $G update-index --force-remove $f; $G update-index --add --cacheinfo ${m:-100644},$h,$f || exit 1
done
tree=$($G write-tree --missing-ok) || exit 1; rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
parents=(); for p; do parents+=(-p "$p"); done
c=$({ cat msg/$msg; printf '\nLegion-Role: implementer\nOmp-Session: 01a2b865-3517-7e94-9c3c-86325a5224dd\n'; } | $G commit-tree $tree "${parents[@]}") || exit 1
$G update-ref refs/keep/$ref $c; echo "$ref $c"
