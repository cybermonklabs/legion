set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
go build ./... > /tmp/b 2>&1; echo "J build exit $?"; grep -v "^go: " /tmp/b | head -20 | sed 's/^/J   /'
t() { n=$1; shift; go test -timeout 40m -v "$@" > /tmp/t 2>&1; c=$?; echo "J test $n exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t) skip=$(grep -cE '^--- SKIP' /tmp/t)"; grep -E '^(ok|FAIL|panic)|^ *--- FAIL' /tmp/t | cut -c1-240 | head -40 | sed 's/^/J   /'; if [ $c != 0 ]; then grep -E '_test.go:[0-9]+: ' /tmp/t | grep -v "cloned from\|KEY FILL" | cut -c1-500 | head -40 | sed 's/^/J     /'; fi; }
A=./internal/dispatch/api/tests
go vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch/... > /tmp/v 2>&1; echo "J vet [testhooks] dispatch exit $?"; grep -v "^go: \|^#" /tmp/v | head -20 | sed 's/^/J   /'
t documents -tags testhooks $A/documents/ -run 'OwnRead|Unreadable|BodyRead'
t routes -tags testhooks $A/routes/ -run 'EachLayers|DeploymentsWrites|OpenAPI|End|KeptAnswer|CallerAnswers|Settings'
t readiness -tags testhooks ./internal/dispatch/delivery/ -run 'Readiness'
t delivery -tags testhooks ./internal/dispatch/delivery/
