#!/usr/bin/env bash
# The whole packages of 8-early, counted.
set -uo pipefail
export DISPATCH_TEST_DATABASE_URL=$DATABASE_URL BROKER_TEST_DATABASE_URL=$DATABASE_URL
cd "$(git rev-parse --show-toplevel)/packages/envoy" || exit 1; mkdir -p /work/out
go test -v -count=1 -p 2 -parallel 8 -vet=off -timeout 60m ./internal/dispatch/mergewindow/... ./internal/dispatch/mergebot/... >/work/out/packages.log 2>&1; a=$?
go test -v -count=1 -parallel 8 -vet=off -timeout 60m -run '^(TestMergeBot|TestTheMergeBot|TestTheShadow|TestMergeWindow|TestAMergeBot)' ./internal/dispatch/api >>/work/out/packages.log 2>&1; b=$?
grep -E '^(ok|FAIL|---- FAIL|--- FAIL|panic)' /work/out/packages.log; awk '/^--- (PASS|FAIL|SKIP): /{c[$2]++} END{for(k in c)print "COUNT",k,c[k]}' /work/out/packages.log
grep -E '^--- (FAIL|SKIP)' /work/out/packages.log | head -20; grep -E '^\s+\S+_test\.go:[0-9]+:' /work/out/packages.log | grep -v storetest | tail -20 | cut -c1-300
echo ran >>"$LEGION_E2E_CASE_RECEIPTS"; exit $((a | b))
