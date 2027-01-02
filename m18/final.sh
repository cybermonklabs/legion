set -eu
cd /legion/scratch/tmp/m18; G=/legion/repos/github.com/cybermonklabs/legion
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
C=$(git -C $G commit-tree $(cat newtree) -p $(cat ours) -p $(cat main) -F /legion/scratch/tmp/m18/msg)
T=$(git -C $G merge-tree --write-tree $C $(cat main.new) | head -1)
H=$(git -C $G commit-tree $T -p $(cat ours) -p $(cat main.new) -F /legion/scratch/tmp/m18/msg)
git -C $G merge-base --is-ancestor $(cat ours) $H; git -C $G merge-base --is-ancestor $(cat main.new) $H
echo $H > head; echo "head $H tree $T"; git -C $G log -1 --format='%an %ae%n%B' $H
