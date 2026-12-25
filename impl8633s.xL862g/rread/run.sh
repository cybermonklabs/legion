#!/bin/bash
# At stage-b's local head (77ea9a21 plus change.diff): vet the store package, run the deposed
# contender's test three times, then each of its two controls once, which must fail it.
set -u
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "rread: the change does not apply"; exit 3; }
echo "rread: applied $(git diff --stat | tail -1)"
T='^TestADeposedContendersLateRepairIsARaceWriteTheChainPassesOver$'
cd packages/envoy
go vet -tags natslive ./internal/fanout/store/; echo "### vet exit $?"
go test -tags natslive -count=3 -timeout 900s -v -run "$T" ./internal/fanout/store/ > /tmp/t.log 2>&1
echo "### test x3 exit $?"
grep -E -- '--- (FAIL|PASS)|_test\.go:[0-9]+:' /tmp/t.log | head -12 | cut -c1-300
for c in stale-lead-after-refused-validation repair-computes-own-fields; do
	echo "### control $c"
	git apply internal/fanout/controls/$c.patch || { echo "control $c: APPLY-FAILED"; continue; }
	go test -tags natslive -count=1 -timeout 600s -v -run "$T" ./internal/fanout/store/ > /tmp/c.log 2>&1
	echo "control $c exit $?"
	grep -E -- '--- (FAIL|PASS)|_test\.go:[0-9]+:' /tmp/c.log | head -6 | cut -c1-300
	git apply -R internal/fanout/controls/$c.patch || { echo "control $c: REVERT-FAILED"; exit 4; }
done
