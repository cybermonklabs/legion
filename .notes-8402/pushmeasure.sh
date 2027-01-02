set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-8402; cd $TMPDIR/engine-probe
c=$(awk '{print $3}' fix5.ids); t=$(bash overlay.sh $c "scratch: a measurement" $PWD/mw); echo "$t"
git -C $R push -f origin "$t:refs/heads/infra-8402/engine-measure" 2>&1 | tail -2
