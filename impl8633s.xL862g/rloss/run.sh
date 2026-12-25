#!/bin/bash
# Both replica-loss tests, scan and router, at 77ea9a21 with stage-b's later commits applied, the
# classifier's floor-read kind among them; full -v output for the takeover request logs.
set -u
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "rloss: the change does not apply"; exit 3; }
echo "rloss: applied $(git diff --stat | tail -1)"
cd packages/envoy
go vet -tags natslive ./internal/fanout/fanouttest/ && echo "vet fanouttest exit 0"
go test -tags natslive -count=1 -timeout 1500s -v -run '^TestEveryPartitionOfALostReplicaResumesWithinFifteenSeconds$' ./internal/fanout/scan/ ./internal/fanout/router/ > /tmp/rloss.log 2>&1
echo "rloss exit $?"
grep -E -- '--- (FAIL|PASS)|^(ok|FAIL)|_test\.go:[0-9]+:|requests.go:[0-9]+:' /tmp/rloss.log | head -80 | cut -c1-300
echo "### floor reads in the takeover logs"
grep -n -E 'authority floor get|counts per kind' /tmp/rloss.log | head -40 | cut -c1-200
cat /tmp/rloss.log
