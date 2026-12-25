#!/bin/bash
# Runs TestADeposedContendersLateRepairIsARaceWriteTheChainPassesOver three times at each stage-b
# commit that touched the lead or authority code, to find the one where it starts failing.
set -u
for c in 1c65ef184c05e63a325161820d31fe97ef47e8ae 2c2683e8cdcb875c2a5db71fb0d91890004d5e93 ac6801e1bc381336ab74a66677a91927a8776fdf 75208242ca4c6d5a5e899be58622728b939e8f5c; do
	echo "### $c"
	git checkout -q --detach "$c" 2>&1 | tail -1 || { echo "checkout failed"; continue; }
	git log --oneline -1 | cat
	(cd packages/envoy && go test -tags natslive -count=3 -timeout 900s -v -run '^TestADeposedContendersLateRepairIsARaceWriteTheChainPassesOver$' ./internal/fanout/store/) > /tmp/b.log 2>&1
	echo "exit $?"
	grep -E -- '--- (FAIL|PASS)|_test\.go:[0-9]+:' /tmp/b.log | head -8 | cut -c1-200
done
