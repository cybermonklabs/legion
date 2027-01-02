set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-8402; cd $TMPDIR/engine-probe
n=$(cut -d' ' -f2 small.ids); ed=$(git -C $R rev-parse origin/legion/INFRA-10564)
t=$(git -C $R merge-tree --write-tree $n $ed)
m=$(git -C $R commit-tree $t -p $n -p $ed -m "chore(dispatch): merge the editor's engine file (#22357) under the server's engine

Omp-Session: 01a2d461-22d4-76b6-ab2f-92780523505d
Legion-Role: implementer")
old=$(cut -d' ' -f1 full.ids)
cs=$(bash overlay.sh $old s $PWD/s); cf=$(bash overlay.sh $old f $PWD/s $PWD/f)
t=$(git -C $R merge-tree --write-tree --merge-base=$cs $m $cf)
echo "$m" > base-full
rm -rf g; mkdir g
git -C $R diff --name-status $m $t | tee g.status
git -C $R diff --name-only --diff-filter=AM $m $t | while read p; do mkdir -p "g/$(dirname "$p")"; git -C $R cat-file blob $t:"$p" > g/"$p"; [ "$(git -C $R ls-tree $t -- "$p" | cut -d' ' -f1)" = 100755 ] && chmod +x g/"$p"; true; done
