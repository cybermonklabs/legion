set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
go build ./... > /tmp/b 2>&1; echo "J build exit $?"; grep -v "^go: " /tmp/b | head -20 | sed 's/^/J   /'
t() { n=$1; shift; go test -timeout 30m -v "$@" > /tmp/t 2>&1; c=$?; echo "J test $n exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t) skip=$(grep -cE '^--- SKIP' /tmp/t)"; grep -E '^(ok|FAIL|panic)|^ *--- (FAIL|SKIP)' /tmp/t | cut -c1-240 | head -30 | sed 's/^/J   /'; if [ $c != 0 ]; then grep -E -A8 '^ *--- FAIL' /tmp/t | grep -v "cloned from\|=== " | cut -c1-300 | head -60 | sed 's/^/J     /'; fi; }
t delivery -tags testhooks ./internal/dispatch/delivery/
t issues -tags testhooks ./internal/dispatch/api/issues/ ./internal/dispatch/model/
for g in testhooks "testhooks e2e" "" twobuild "testhooks multiprocess"; do go vet -tags "$g" ./... > /tmp/v 2>&1; echo "J vet [$g] exit $?"; grep -v "^go: " /tmp/v | head -20 | sed 's/^/J   /'; done
