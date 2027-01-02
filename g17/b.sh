set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
t() { n=$1; shift; go test -v "$@" 2>&1 | tee /tmp/t | grep --line-buffered -E '^ *--- FAIL' | sed -u "s/^/D F $n /"; c=${PIPESTATUS[0]}; echo "D test $n exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t) skip=$(grep -cE '^--- SKIP' /tmp/t)"; grep -E '^(ok|FAIL|panic)|^	+Test|running tests' /tmp/t | cut -c1-240 | head -90 | sed 's/^/D   /'; if [ $c != 0 ]; then grep -E '_test.go:[0-9]+: |^[^ ]*\.go:[0-9]+:[0-9]+: |DATA RACE' /tmp/t | grep -v "cloned from\|KEY FILL" | cut -c1-600 | head -200 | sed 's/^/D     /'; fi; }
t store -timeout 40m -tags testhooks ./internal/dispatch/store/
t advisory -timeout 20m -tags testhooks ./internal/dispatch/store/advisorystore/ ./internal/dispatch/store/storetest/ ./internal/dispatch/outbox/ ./internal/dispatch/events/ ./internal/dispatch/githubapp/ ./internal/dispatch/telemetry/... ./internal/dispatch/mergebot/mergebotstore/ ./internal/pglisten/ ./internal/dispatch/legion/legionbench/
