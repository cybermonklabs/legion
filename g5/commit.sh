set -eu
cd $TMPDIR/join/legion
T5=fd4236351981e694da252e1e976a4db68b198e3f; H=b2a5913347715e1fce725ddb796599071dbe7d4c
export GIT_INDEX_FILE=$TMPDIR/rec/g5/index
cp "$(env -u GIT_INDEX_FILE git rev-parse --path-format=absolute --git-path index)" $GIT_INDEX_FILE
git add -A
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
full=$(git write-tree)
for f in packages/envoy/frameprojects/frameprojects.go packages/envoy/internal/dispatch/acpview/fold.go; do git update-index --cacheinfo 100644,$(git rev-parse $T5:$f),$f; done
tree=$(git write-tree)
tr=$'\n\nOmp-Session: 01a2cfc4-bd68-7cf8-9a3a-c2d063a5049b\nLegion-Role: implementer'
join=$(git commit-tree $tree -p $H -p $T5 -m "trial: join the release without the delivery record with the group g0102-5 (INFRA-10519)$tr")
rep=$(git commit-tree $full -p $join -m "trial: repair three errors of the group so that it compiles (INFRA-10519)$tr")
echo "$join" > $TMPDIR/rec/g5/join.txt; echo "$rep" > $TMPDIR/rec/g5/rep.txt
echo "join $join repair $rep"
