#!/usr/bin/env bash
# early-exact.sh: qualifies isolated no-direct listener proof and both-listener stop/start lifecycle
set -euo pipefail
T=/legion/scratch/tmp/tester; W=/legion/workspaces/cybermonklabs/legion/infra-8612; D=/legion/scratch/tmp/infra8612.qSP3vY/merge; L=scripts/e2e/lib
V=$(cat $T/later/early-additional.commit); M=$T/later/early-exact-matrix.txt
X=$(mktemp -d $T/later/tree.XXXXXX); trap 'rm -rf "$X" "$X.index"' EXIT
git -C $W archive $V scripts packages/envoy-client packages/dispatch/e2e packages/contracts packages/pi-shared packages/pi-envoy packages/claude-envoy packages/daemon/docker .omp-pin package.json | tar -x -C $X
cp $T/later/host-records-early-return.ts $X/$L/
python3 $T/later/listener-lifecycle-wire.py $X/$L/host-records-stack.sh
bash -n $X/$L/host-records-stack.sh
ln -s $D/node_modules $X/node_modules; for p in $X/packages/*; do [ -d "$D/packages/${p##*/}/node_modules" ] && [ ! -e "$p/node_modules" ] && ln -s "$D/packages/${p##*/}/node_modules" "$p/node_modules"; done; [ -e $D/scripts/node_modules ] && ln -s $D/scripts/node_modules $X/scripts/node_modules
bun build --target=bun --packages=external --outdir=$X/out $X/scripts/e2e/host-records-relay.ts > $X/log 2>&1 || { grep error $X/log | head; exit 1; }
while IFS='|' read -r n h base ver env cases bridge; do for c in $cases; do
  (cd $X && env HOST_RECORDS_VALIDATE_ONLY=1 $env bun scripts/e2e/host-records-relay.ts --host $h --case ${c%%/*} --schedule ${c#*/} --base $base --evidence-dir $T/later/none >$X/sel 2>&1) || { echo "NOT SELECTED $n $c: $(head -c 300 $X/sel)"; exit 1; }
done; done < $M; echo "every schedule of $M is selected"
rc=0; (cd $X/scripts && node --max-old-space-size=1536 $D/node_modules/typescript/bin/tsc --noEmit --skipLibCheck --strict --exactOptionalPropertyTypes false --target esnext --module preserve --moduleResolution bundler --types bun --allowImportingTsExtensions e2e/host-records-relay.ts) > $X/types.log 2>&1 || rc=$?
[ $rc -le 2 ] || { tail -5 $X/types.log; exit 1; }
if grep '^e2e/lib/host-records' $X/types.log; then exit 1; fi; echo "driver types: no diagnostics (tsc $rc)"
export GIT_INDEX_FILE=$X.index; git -C $W read-tree $V
git -C $W update-index --cacheinfo "100644,$(git -C $W hash-object -w $X/$L/host-records-early-return.ts),$L/host-records-early-return.ts"
git -C $W update-index --cacheinfo "100755,$(git -C $W hash-object -w $X/$L/host-records-stack.sh),$L/host-records-stack.sh"
C=$(git -C $W commit-tree "$(git -C $W write-tree)" -p $V -m $'scratch: early return with no direct mail at registration (INFRA-8612 tester)\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d')
git -C $W diff --stat $V $C | tail -2; echo $C > $T/later/early-exact.commit; echo "driver $C"
