#!/bin/bash
cd /legion/scratch/tmp/gw-stageb || exit 2
L=/legion/scratch/tmp/impl8633s.xL862g/build.lock
echo "### apply --check every control"
bad=0; for p in packages/envoy/internal/fanout/controls/*.patch; do git apply --check "$p" 2>/dev/null || { echo "NOAPPLY $p"; bad=$((bad+1)); }; done; echo "controls not applying: $bad"
echo "### gofmt"; gofmt -l packages/envoy/internal/fanout/store/
echo "### vet store"
flock -o -w 3600 $L go -C packages/envoy vet -tags natslive ./internal/fanout/store/ 2>&1 | tail -5; echo "vet exit ${PIPESTATUS[0]}"
echo "### green"
s=$(date +%s); flock -o -w 3600 $L go -C packages/envoy test -tags natslive -parallel 1 -count=1 -v -timeout 300s -run '^(TestADamageStopDuringARefreshStands|TestAContenderWhoseInstallIsRefusedForRoomActivatesOnceBothFencesInstall|TestARefreshRefusedForRoomForADayAlerts)$' ./internal/fanout/store/ 2>&1 | grep -E -- '^(--- |ok|FAIL|panic)|_test.go:[0-9]+:' | head -20; echo "green $(( $(date +%s)-s ))s"
echo "### control mm-store-refresh-writes-start-copy"
git apply packages/envoy/internal/fanout/controls/mm-store-refresh-writes-start-copy.patch && {
 s=$(date +%s); flock -o -w 3600 $L go -C packages/envoy test -tags natslive -parallel 1 -count=1 -timeout 300s -run '^TestADamageStopDuringARefreshStands$' ./internal/fanout/store/ 2>&1 | grep -E -- '^(--- |ok|FAIL|panic)|_test.go:[0-9]+:' | head -8; echo "control $(( $(date +%s)-s ))s"
 git apply -R packages/envoy/internal/fanout/controls/mm-store-refresh-writes-start-copy.patch; }
git status --short | head
echo done
