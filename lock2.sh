set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
go test -timeout 40m -tags testhooks -v ./internal/dispatch/store/ -run 'TestThisChangesMigrationsTakeNo' > /tmp/t 2>&1; echo "M exit $?"
grep -E "_test.go:[0-9]+: " /tmp/t | grep -v "cloned from\|builds or drops an index concurrently\|took no lock above\|lock on existing relation" | cut -c1-1200 | head -60 | sed 's/^/M  /'
grep -E "20270103" /tmp/t | cut -c1-1500 | head -40 | sed 's/^/M  /'
