set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
t() { n=$1; shift; go test -v "$@" > /tmp/t 2>&1; c=$?; echo "J test $n exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t) skip=$(grep -cE '^--- SKIP' /tmp/t)"; grep -E '^(ok|FAIL|panic)|^ *--- FAIL' /tmp/t | cut -c1-240 | head -60 | sed 's/^/J   /'; if [ $c != 0 ]; then grep -E '_test.go:[0-9]+: ' /tmp/t | grep -v "cloned from\|KEY FILL" | cut -c1-500 | head -60 | sed 's/^/J     /'; fi; }
P=./internal/dispatch/api/tests/access/
t hook -timeout 3m -tags testhooks $P -run '^TestADocumentWritesReadOfItsWritersGrantsIsInItsObservedAuthTime$'
t pool -timeout 6m -tags testhooks $P -run '^(TestARouteOnTheRequestPoolAsksAsItsCaller|TestServiceToken.*|TestAServiceTokens.*|TestMeInbox.*|TestOutsideTaskRoster.*|TestAStopKeeps.*|TestAPersonAndTheir.*)$'
t rest -timeout 20m -tags testhooks $P -skip '^TestADocumentWritesReadOfItsWritersGrantsIsInItsObservedAuthTime$'
t sight -timeout 15m -tags testhooks ./internal/dispatch/api/tests/sight/
