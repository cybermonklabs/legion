#!/bin/bash
# At 6a2e1dd2d4 plus change.diff (SessionStart's five commits): vet the load harness's package and
# run its whole test selection once.
set -u
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "session-start: the change does not apply"; exit 3; }
echo "session-start: applied $(git diff --stat | tail -1)"
cd packages/envoy
go vet ./loadtest/envoyload/; echo "### vet exit $?"
go test -count=1 -timeout 3000s ./loadtest/envoyload/ > /tmp/t.log 2>&1
echo "### test exit $?"
grep -E -- '^(--- FAIL|FAIL|ok|panic)|_test\.go:[0-9]+:' /tmp/t.log | head -80 | cut -c1-400
tail -5 /tmp/t.log
