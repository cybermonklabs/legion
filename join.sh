set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
go build ./... > /tmp/b 2>&1; echo "K build exit $?"; grep -v "^go: " /tmp/b | head -40 | sed 's/^/K   /'
for t in testhooks "testhooks e2e" twobuild "testhooks multiprocess"; do
  go vet -tags "$t" ./internal/dispatch/... ./cmd/dispatch/... > /tmp/v 2>&1; c=$?
  echo "K vet [$t] exit $c"; grep -v "^go: " /tmp/v | cut -c1-260 | head -60 | sed 's/^/K   /'
done
t() { n=$1; shift; go test -timeout 40m -v "$@" > /tmp/t 2>&1; c=$?; echo "K test $n exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t) skip=$(grep -cE '^--- SKIP' /tmp/t)"; grep -E '^(ok|FAIL|panic)|^ *--- (FAIL|SKIP)' /tmp/t | cut -c1-240 | head -80 | sed 's/^/K   /'; if [ $c != 0 ]; then grep -E -A10 '^ *--- FAIL' /tmp/t | grep -v "cloned from\|=== " | cut -c1-420 | head -260 | sed 's/^/K     /'; fi; }
t delivery -tags testhooks ./internal/dispatch/delivery/
t store -tags testhooks ./internal/dispatch/store/...
t issues -tags testhooks ./internal/dispatch/api/tests/issues/ ./internal/dispatch/api/tests/legion/ ./internal/dispatch/api/tests/workflow/
t refs -tags testhooks ./internal/dispatch/refs/... ./internal/dispatch/architecture/... ./internal/dispatch/api/tests/routes/
