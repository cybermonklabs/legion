set -eu
cd /legion/scratch/tmp/m19; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_INDEX_FILE=/legion/scratch/tmp/m19/index
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
rm -f "$GIT_INDEX_FILE"; git read-tree "$(cat tree)"
while read -r f; do
  mode=$(git ls-tree "$(cat tree)" -- "$f" | cut -d' ' -f1); [ -n "$mode" ]
  printf '%s %s\t%s\n' "$mode" "$(git hash-object -w "s/$f")" "$f"
done < solved | git update-index --index-info
git write-tree > newtree
H=$(git commit-tree "$(cat newtree)" -p "$(cat ../w2/head)" -p "$(cat ../m18/head)" -F msg)
echo "$H" > head; echo "head $H tree $(cat newtree)"
! git grep -nE '^(<<<<<<<|>>>>>>>|\|\|\|\|\|\|\|) ' "$H" -- packages/envoy scripts
