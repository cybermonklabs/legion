#!/bin/bash
cd /legion/scratch/tmp/gw-bench/packages/envoy || exit 2
L=/legion/scratch/tmp/impl8633s.xL862g/build.lock
echo "### red: render test before regeneration"
s=$(date +%s); flock -o -w 3600 $L go test -count=1 -run '^TestTheNativeRunFilesRenderIntoTheirArmsAndFaults$' ./loadtest/envoyload 2>&1 | grep -E -- '--- FAIL|^(ok|FAIL)|want the benchmark commit with|Batch is' | sort | uniq -c | sort -rn | head -8; echo "red took $(( $(date +%s)-s ))s"
echo "### generate"
flock -o -w 3600 $L go test -count=1 -run '^TestWriteNativeRunFiles$' ./loadtest/envoyload -args -write-native-runs 2>&1 | tail -3
echo "### files changed"
git -C /legion/scratch/tmp/gw-bench status --short | awk '{print $1}' | sort | uniq -c
git -C /legion/scratch/tmp/gw-bench diff --stat | tail -1
echo "### green"
s=$(date +%s); flock -o -w 3600 $L go test -count=1 -v -run '^TestTheNativeRunFilesRenderIntoTheirArmsAndFaults$' ./loadtest/envoyload 2>&1 | grep -E -- '^(--- |ok|FAIL)' | sort | uniq -c | head -20; echo "green took $(( $(date +%s)-s ))s"
echo "### other tests of the files"
flock -o -w 3600 $L go test -count=1 -run '^(TestTheNativeDriverSetsEverySettingFanoutprotoRequires|TestAPhasesDecisionTraceDefaultsOnAndTheFirstPhaseStartsEachReplica|TestAFillMailboxesEventIsRefusedOutsideItsPhaseAndBounds)$' ./loadtest/envoyload 2>&1 | tail -3
echo "### gofmt"
gofmt -l loadtest/envoyload/runs_native_test.go
echo done
