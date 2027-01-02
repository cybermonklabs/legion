#!/bin/bash
# run-in.sh <worktree> <log name> <test regexp>
cd $TMPDIR/i7055/$1/packages/envoy
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
go test -c -tags testhooks -o $TMPDIR/i7055/runs/$1.test ./internal/roleservice/server || exit 1
cd internal/roleservice/server; timeout 900 $TMPDIR/i7055/runs/$1.test -test.run "$3" -test.v -test.timeout ${LIMIT:-6m} > $TMPDIR/i7055/runs/$2.log 2>&1
grep -anE '^(---|ok|FAIL|PASS|panic|\s+---)|_test.go:[0-9]+:|Messages:|Error:  ' $TMPDIR/i7055/runs/$2.log | grep -v 'logged:' | cut -c1-500 | head -50
