#!/usr/bin/env bash
set -uo pipefail
mkdir -p /work/res
export GOFLAGS=-buildvcs=false CAPTURE=/work/res/capture.jsonl
cd packages/envoy
go vet -tags testhooks ./internal/dispatch/pmdoc/... 2>&1 | head -60 > /work/res/vet.txt
go test -tags testhooks -count=1 -timeout 45m -json ./internal/dispatch/pmdoc -skip "${SKIP:-TenthOf|TwentyThousand|Headroom|PrunedSearch|EveryStandInIsWhere|ReachTheMovesPath}" > /work/res/hooks.json 2> /work/res/hooks.err
echo "hooks exit $?"
CAPTURE=/work/res/capture-plain.jsonl go test -count=1 -timeout 30m -json ./internal/dispatch/pmdoc > /work/res/plain.json 2> /work/res/plain.err
echo "plain exit $?"
for f in hooks plain; do
  grep -c '"Action":"fail"' /work/res/$f.json
  grep '"Action":"output"' /work/res/$f.json | grep -v '=== \|--- PASS\|PASS\|^ok' > /work/res/$f.out
done
cat /work/res/vet.txt | head -20
ls -la /work/res
gzip /work/res/*.json /work/res/*.jsonl
