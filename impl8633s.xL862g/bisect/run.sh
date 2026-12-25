#!/bin/bash
# Runs TestADeposedContendersLateRepairIsARaceWriteTheChainPassesOver three times at each stage-b
# commit that touched the lead or authority code, to find the one where it starts failing.
set -u
for c in 1ca5a808e29dfe43089ee77951fbb232d7c5ef09 8c00512bca2482b0201cdf0df181e83fe36c10b3 3f07b5e6cbddf03d96a41f01134d5dffb1da808d 7c7eb12cfed2a2c070b26e0c8130e6ef74f0fa4e 77ea9a21644927fb5e4f2dc673df0ac8a0bc9d6c; do
	echo "### $c"
	git checkout -q --detach "$c" 2>&1 | tail -1 || { echo "checkout failed"; continue; }
	git log --oneline -1 | cat
	(cd packages/envoy && go test -tags natslive -count=3 -timeout 900s -v -run '^TestADeposedContendersLateRepairIsARaceWriteTheChainPassesOver$' ./internal/fanout/store/) > /tmp/b.log 2>&1
	echo "exit $?"
	grep -E -- '--- (FAIL|PASS)|_test\.go:[0-9]+:' /tmp/b.log | head -8 | cut -c1-200
done
