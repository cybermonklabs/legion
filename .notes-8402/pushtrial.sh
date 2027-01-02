set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-8402; cd $TMPDIR/engine-probe
m=$(cat merge.id); c=$(bash overlay.sh $m "$(cat msg-b.txt)" $PWD/g)
t=$(bash overlay.sh $c "scratch: the trial's workflow" $PWD/w)
echo "$m $c $t" > fix4.ids; cat fix4.ids
git -C $R diff --stat $m $c | tail -20
git -C $R push -f origin "$t:refs/heads/infra-8402/engine-trial-full" 2>&1 | tail -2
