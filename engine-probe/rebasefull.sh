set -euo pipefail
P=$TMPDIR/engine-probe; R=/legion/workspaces/cybermonklabs/legion/infra-8402; cd $P
S=$1 X=$2
F=$(bash overlay.sh $(cat base-full) "scratch: the full engine on its old base" $P/g)
bt=$(git -C $R merge-tree --write-tree $S $X | head -1)
B=$(git -C $R commit-tree $bt -p $S -p $X -F $P/merge10564.msg)
if ! out=$(git -C $R merge-tree --write-tree --name-only $F $B); then echo "conflict"; echo "$out" | head -20; echo "$F $B $(echo "$out" | head -1)" > rebase.state; exit 1; fi
rt=$(echo "$out" | head -1)
(cd g && find . -type f -printf '%P\n') | while read -r p; do
  if ! git -C $R cat-file -e $rt:$p 2>/dev/null; then echo "gone $p"; continue; fi
  git -C $R cat-file blob $rt:$p > rebase.tmp
  cmp -s rebase.tmp g/$p || { echo "takes main's lines: $p"; cat rebase.tmp > g/$p; }
done
echo $B > base-full
c=$(bash overlay.sh $B "check" $P/g)
echo "trees equal: $([ $(git -C $R rev-parse $c^{tree}) = $(git -C $R rev-parse $rt^{tree} 2>/dev/null || echo $rt) ] && echo yes || git -C $R diff --stat $rt $c | tail -5)"
