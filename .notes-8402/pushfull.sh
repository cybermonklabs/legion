set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-8402; cd $TMPDIR/engine-probe
m=$(cat base-full); c=$(bash overlay.sh $m "scratch: the full engine" $PWD/g)
t=$(bash overlay.sh $c "scratch: the trial's workflow ${1:-}" $PWD/w)
echo "$m $c $t" > full.ids; cat full.ids
git -C $R diff --stat $m $c | tail -40
git -C $R push -f origin "$t:refs/heads/infra-8402/engine-trial-full" 2>&1 | tail -1
