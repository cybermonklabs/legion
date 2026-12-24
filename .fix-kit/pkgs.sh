set -u
cd /work/src/packages/envoy
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_PG_STAT_DATABASE_URL="$LEGION_TEST_PG_DSN"
echo "GOTEST HEAD $(git rev-parse HEAD)"
go test -p 4 -count=1 -timeout 40m ./internal/cistore ./internal/dispatch/cireconcile ./internal/dispatch/delivery ./internal/webhook > /work/tmp/pkgs.log 2>&1; c=$?
echo "GOTEST EXIT $c"
grep -E '^(ok|FAIL|---|panic)|_test\.go:[0-9]+:' /work/tmp/pkgs.log | grep -v 'storetest: ' | head -200 | cut -c1-900 | sed 's/^/PKG /'
exit $c
