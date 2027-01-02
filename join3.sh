set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
go build ./... > /tmp/b 2>&1; echo "Q build exit $?"; grep -v "^go: " /tmp/b | head -20 | sed 's/^/Q   /'
t() { n=$1; shift; go test -timeout 40m -v "$@" > /tmp/t 2>&1; c=$?; echo "Q test $n exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t) skip=$(grep -cE '^--- SKIP' /tmp/t)"; grep -E '^(ok|FAIL|panic)|^ *--- FAIL' /tmp/t | cut -c1-240 | head -60 | sed 's/^/Q   /'; if [ $c != 0 ]; then
  for f in $(grep -oE '^ *--- FAIL: [^ ]+' /tmp/t | sed 's/.*FAIL: //' | grep -v / | head -12); do echo "Q  @@ $f"; go test -timeout 20m -v "$@" -run "^$f\$" 2>&1 | grep -E "_test.go:[0-9]+: |panic" | grep -v "cloned from" | cut -c1-700 | head -12 | sed 's/^/Q      /'; done; fi; }
t store -tags testhooks ./internal/dispatch/store/
t legion -tags testhooks ./internal/dispatch/api/tests/legion/
t workflow -tags testhooks ./internal/dispatch/api/tests/workflow/
t delivery -tags testhooks ./internal/dispatch/delivery/
for t in testhooks "testhooks e2e" twobuild "testhooks multiprocess"; do go vet -tags "$t" ./internal/dispatch/... ./cmd/dispatch/... > /tmp/v 2>&1; echo "Q vet [$t] exit $?"; grep -v "^go: " /tmp/v | head -20 | sed 's/^/Q   /'; done
