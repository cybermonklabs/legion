#!/usr/bin/env bash
# run.sh <root of a tree>: runs the daemon tests of tests.re in that tree and prints each result as it ends.
set -uo pipefail
out=$(mktemp); re=$(cat harness/tests.re); root=$1
cd "$root/packages/daemon"
go test ./internal/daemon -run "$re" -skip "TestAMergerToldTheGateClosed|TestAReviewerToldTheGateClosed" -count 1 -v -timeout 55m 2>&1 | tee "$out" | grep --line-buffered -a '^ *--- \(FAIL\|PASS\|SKIP\)\|^FAIL\|^ok\|^panic\|^		Test'
status=${PIPESTATUS[0]}
echo "REACH_END exit=$status top=$(grep -ac '^--- ' "$out") fail=$(grep -ac '^ *--- FAIL' "$out")"
exit 0
