set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}" BROKER_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
go test -tags testhooks -c -o /tmp/delivery.test ./internal/dispatch/delivery || exit 1
cd internal/dispatch/delivery
for p in 1 8 64; do
  /tmp/delivery.test -test.run '^TestReadinessFence' -test.count=12 -test.parallel $p -test.v > /tmp/o 2>&1
  echo "K parallel $p: exit $? pass $(grep -cE '^--- PASS: TestReadinessFenceUsesCheckRunIngressBeforeSettlement' /tmp/o) fail $(grep -cE '^--- FAIL: TestReadinessFenceUsesCheckRunIngressBeforeSettlement' /tmp/o) others failed: $(grep -E '^--- FAIL' /tmp/o | grep -v IngressBefore | sort | uniq -c | tr '\n' ';')"
  grep -E '^ +--- FAIL' /tmp/o | sed 's/(.*//' | sort | uniq -c | sed 's/^/K   /'
done
