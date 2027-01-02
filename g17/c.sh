set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
t() { n=$1; shift; go test -v "$@" > /tmp/t 2>&1; c=$?; echo "D test $n exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t) skip=$(grep -cE '^--- SKIP' /tmp/t)"; grep -E '^(ok|FAIL|panic)|^ *--- FAIL' /tmp/t | cut -c1-240 | head -90 | sed 's/^/D   /'; if [ $c != 0 ]; then grep -E '_test.go:[0-9]+: |^[^ ]*\.go:[0-9]+:[0-9]+: |DATA RACE' /tmp/t | grep -v "cloned from\|KEY FILL" | cut -c1-600 | head -150 | sed 's/^/D     /'; fi; }
t cmd -timeout 40m -tags testhooks ./cmd/dispatch/
t api -timeout 40m -tags testhooks ./internal/dispatch/api/tests/delivery/ ./internal/dispatch/api/tests/legion/ ./internal/dispatch/api/tests/issues/ ./internal/dispatch/api/tests/sight/ ./internal/dispatch/api/tests/requests/ ./internal/dispatch/api/tests/writes/ ./internal/dispatch/api/tests/rest/ ./internal/dispatch/api/tests/routes/ ./internal/dispatch/api/tests/documents/ ./internal/dispatch/api/tests/checks/ ./internal/dispatch/api/tests/access/ ./internal/dispatch/api/apicode/ ./internal/dispatch/api/core/... ./internal/dispatch/api/apitest/... ./internal/dispatch/api/delivery/
t workflow -timeout 40m -tags testhooks ./internal/dispatch/api/tests/workflow/
