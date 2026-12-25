#!/bin/bash
set -u
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "fix2: the change does not apply at $(git rev-parse HEAD)"; exit 3; }
echo "fix2: applied $(git diff --stat | tail -1)"
cd packages/envoy
echo "### vet store"
go vet -tags natslive ./internal/fanout/store/ && echo "vet exit 0" || echo "VET FAILED"
echo "### store package, natslive"
start=$(date +%s)
go test -tags natslive -count=1 -timeout 3300s -v ./internal/fanout/store/ > /tmp/store.log 2>&1
echo "store exit $? took $(( $(date +%s) - start ))s"
grep -E '^(--- FAIL|ok |FAIL|panic:)' /tmp/store.log
grep -c -- '^--- PASS' /tmp/store.log
grep -E -- '^--- (PASS|FAIL): (TestABackfillCopyStoredAgainUnderANonceSettlesWithItsRegistration|TestARebuiltCopyStoredAgainUnderANonceSettlesPastTheRebuildInPlace|TestThreeHundredForeignDuplicatesOfOneSourceSettleAcrossATakeover|TestACommitDuringARebuildInPlaceKeepsTheRestoreOwed)' /tmp/store.log
cd ../..
for c in settle-from-write-source rebuild-settle-from-write-source copy-source-headers pass-source-digest nonce-bound-in-checkpoint rebuild-to-tail; do
	p=packages/envoy/internal/fanout/controls/$c.patch
	echo "##### $c"
	git apply --whitespace=nowarn "$p" || { echo "CONTROL-APPLY-FAILED $c"; continue; }
	grep -E '^  go -C packages/envoy test ' "$p" > /tmp/cmds.txt
	while read -r cmd; do
		echo "=== $cmd"
		start=$(date +%s)
		eval "$cmd" </dev/null >/tmp/out.txt 2>&1
		grep -E '^(--- FAIL|--- PASS|ok |FAIL|panic:)' /tmp/out.txt | head -20
		grep -E '_test\.go:[0-9]+:' /tmp/out.txt | head -3 | cut -c1-300
		echo "(took $(($(date +%s) - start))s)"
	done < /tmp/cmds.txt
	git apply -R --whitespace=nowarn "$p" || { echo "CONTROL-REVERT-FAILED $c"; exit 4; }
done
echo "fix2: done"
