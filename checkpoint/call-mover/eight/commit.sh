# commit.sh: for the caller. Makes the commit of the tool and of each piece from its tree and message file, keeps them as refs/tmp/keep/call-mover-*, and writes their hashes into the texts
. "$(dirname "$0")/names.sh"; cd $W
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
made() { # <name> <tree> <parent>
  local c; c=$(git commit-tree $2 -p $3 -F $E/message-$1.txt) || exit 1; git update-ref refs/tmp/keep/call-mover-$1 $c; echo "$1=$c"; }
tree() { python3 -I -c "import json; print(json.load(open('$E/piece-$1.json'))['tree'])"; }
K=refs/tmp/keep/call-mover-tool; args=
[ "$(git rev-parse $K^{tree})" = "$(cat $E/tool.tree)" ] && args="tool=$(git rev-parse $K)" || args=$(made tool $(cat $E/tool.tree) $(git rev-parse $K))
one=$(made 1 $(tree 1) $(cat $E/main)); args="$args $one"
for n in 2 3 4 5; do args="$args $(made $n $(tree $n) ${one#1=})"; done
echo $args | tr ' ' '\n'; python3 -I $E/texts.py $args
