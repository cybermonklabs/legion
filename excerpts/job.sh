set -u
echo "$TEST" | base64 -d | gzip -d > packages/envoy/internal/dispatch/docs/excerpts_timed_test.go
export DISPATCH_TEST_DATABASE_URL=${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN} LOCK_HOLDS_COPIES=20 LOCK_HOLDS_ROWS=X LOCK_HOLDS_REPEAT=1
cd packages/envoy; echo "=== head $(git rev-parse HEAD) $(date +%T)"
go test -count=1 -v -tags testhooks -timeout 80m -run '^TestMeasureLockHolds$' ./internal/dispatch/docs > /tmp/x.out 2>&1; echo "=== exit $? $(date +%T)"
grep -E 'EXCERPTS|LOCK (ROW|HOLD|PART) |ROW X|HOLD X|PART X|^panic|^ *--- |_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: |^FAIL|^ok' /tmp/x.out | grep -v 'cloned from' | cut -c1-500 | head -200
