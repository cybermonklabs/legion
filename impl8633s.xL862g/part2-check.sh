#!/bin/bash
cd /legion/scratch/tmp/gw-stageb || exit 2
L=/legion/scratch/tmp/impl8633s.xL862g/build.lock
echo "### apply --check every control"
bad=0; for p in packages/envoy/internal/fanout/controls/*.patch; do git apply --check "$p" 2>/dev/null || { echo "NOAPPLY $p"; bad=$((bad+1)); }; done; echo "controls not applying: $bad"
echo "### gofmt"; gofmt -l packages/envoy/internal/fanout/ packages/envoy/listenerwire/
echo "### vet"
s=$(date +%s); flock -o -w 3600 $L go -C packages/envoy vet -tags natslive ./internal/fanout/protocol/ ./internal/fanout/scan/ ./internal/fanout/store/ ./internal/fanout/service/ ./internal/fanout/router/ ./internal/fanout/fanouttest/ ./internal/fanout/replay/ ./listenerwire/ ./cmd/fanout/ ./cmd/fanoutproto/ 2>&1 | tail -15; echo "vet exit ${PIPESTATUS[0]} $(( $(date +%s)-s ))s"
echo done
