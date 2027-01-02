set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
go test -timeout 40m -tags testhooks -v ./internal/dispatch/store/ -run 'TestThisChangesMigrationsTakeNo|LockForm|TestRetire|TestIndexRetired|TestAnIssueIsDeletedBetween|TestNothingInTheSchema|TestContentRowSecurityMigration|TestTheDatabaseHoldsWhat' > /tmp/t 2>&1; echo "M exit $?"
grep -E "^ *--- |_test.go:[0-9]+: " /tmp/t | grep -v "cloned from\|builds or drops an index concurrently" | cut -c1-900 | head -150 | sed 's/^/M  /'
