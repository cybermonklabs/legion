# repair_pair.sh <#20148's newer join>: the pair fb3cbaea20 with each file in which that join differs from a7f377abc6, when none of them is a solved file
set -eu
M=/legion/scratch/tmp/m23; cd /legion/repos/github.com/cybermonklabs/legion; SR=$1; OLD=fb3cbaea200ffa26a0ec01084135eff4613db480; WAS=a7f377abc6e97a18cc0397cb3f05d2444ed6826b; A=$(cat $M/headfix)
git cat-file -e $SR^{commit} 2>/dev/null || git fetch -q --no-tags origin $SR
git diff --name-status $WAS $SR; n=0
export GIT_INDEX_FILE=$M/indexr; rm -f $GIT_INDEX_FILE; git read-tree $OLD
for f in $(git diff --name-only $WAS $SR); do
  [ "$(git rev-parse -q --verify $OLD:$f || echo none)" = "$(git rev-parse -q --verify $WAS:$f || echo none)" ] || { echo "the pair does not hold $f as $WAS has it: build it anew"; exit 7; }
  if e=$(git ls-tree $SR $f) && [ -n "$e" ]; then git update-index --add --cacheinfo $(echo "$e" | awk '{print $1","$3}'),$f; else git update-index --force-remove $f; fi; n=$((n+1))
done
T=$(git write-tree); unset GIT_INDEX_FILE; [ $n -gt 0 ] || { echo "no difference"; exit 7; }
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
K=$(git commit-tree $T -p $A -p $SR -F $M/msgpair); [ ${#K} = 40 ]; echo $K > $M/headpair; echo "pair $K"; git diff --stat $OLD $K
