set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-8402; cd $TMPDIR/engine-probe
m=$(cat merge.id); b=$(bash overlay.sh $m "$(cat msg-b.txt)" $PWD/gb); c=$(bash overlay.sh $b "$(cat msg-places.txt)" $PWD/g)
t=$(bash overlay.sh $c "scratch: the trial's workflow" $PWD/w)
echo "$m $b $c $t" > fix5.ids; cat fix5.ids
git -C $R diff --stat $b $c | tail -12
for i in 1 2 3 4 5 6 7 8; do git -C $R -c pack.threads=1 -c pack.windowMemory=8m -c core.packedGitLimit=32m push -q -f origin "$t:refs/heads/infra-8402/engine-trial-full" && echo pushed && break; sleep 6; done
