set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
t() { n=$1; shift; go test -timeout 40m -v "$@" > /tmp/t 2>&1; c=$?; echo "L test $n exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t) skip=$(grep -cE '^--- SKIP' /tmp/t)"; grep -E '^(ok|FAIL|panic)|^ *--- (FAIL|SKIP)' /tmp/t | cut -c1-240 | head -80 | sed 's/^/L   /'; if [ $c != 0 ]; then grep -E '_test.go:[0-9]+:|build failed|^[a-z/_]+\.go:' /tmp/t | grep -v "cloned from\|=== " | cut -c1-420 | head -200 | sed 's/^/L     /'; fi; }
t delivery -tags testhooks ./internal/dispatch/delivery/
t issues -tags testhooks ./internal/dispatch/api/tests/issues/
t cmd -tags testhooks ./cmd/dispatch/ -run 'GitHub|Caller|StartUp|Startup|Roles'
for t in "testhooks e2e" twobuild "testhooks multiprocess"; do go vet -tags "$t" ./internal/dispatch/... ./cmd/dispatch/... > /tmp/v 2>&1; echo "L vet [$t] exit $?"; grep -v "^go: " /tmp/v | head -20 | sed 's/^/L   /'; done
