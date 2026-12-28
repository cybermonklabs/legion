#!/usr/bin/env bash
# The package delivery whole, counted.
set -uo pipefail
export DISPATCH_TEST_DATABASE_URL=$DATABASE_URL BROKER_TEST_DATABASE_URL=$DATABASE_URL
cd "$(git rev-parse --show-toplevel)/packages/envoy" || exit 1; mkdir -p /work/out
go test -v -count=1 -p 2 -parallel 8 -vet=off -timeout 60m ./internal/dispatch/delivery/... ./internal/lint/lockwaits >/work/out/delivery.log 2>&1; a=$?
grep -E '^(ok|FAIL|--- FAIL|panic)' /work/out/delivery.log; awk '/^--- (PASS|FAIL|SKIP): /{c[$2]++} END{for(k in c)print "COUNT",k,c[k]}' /work/out/delivery.log
grep -E '^\s+\S+_test\.go:[0-9]+:' /work/out/delivery.log | grep -v storetest | tail -20 | cut -c1-300
echo ran >>"$LEGION_E2E_CASE_RECEIPTS"; exit $a
