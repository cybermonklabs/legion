set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
t() { n=$1; shift; go test -v "$@" > /tmp/t 2>&1; c=$?; echo "D test $n exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t) skip=$(grep -cE '^--- SKIP' /tmp/t)"; grep -E '^(ok|FAIL|panic)|^ *--- FAIL' /tmp/t | cut -c1-240 | head -40 | sed 's/^/D   /'; if [ $c != 0 ]; then grep -E '_test.go:[0-9]+: |^[^ ]*\.go:[0-9]+:[0-9]+: ' /tmp/t | grep -v "cloned from\|KEY FILL" | cut -c1-500 | head -40 | sed 's/^/D     /'; fi; }
for g in testhooks "" twobuild; do go vet -tags "$g" ./internal/dispatch/delivery/ ./internal/dispatch/store/ ./internal/dispatch/store/advisorystore/ ./cmd/dispatch/ > /tmp/b 2>&1; echo "D vet4 [$g] exit $?"; grep -v "^go: \|^#" /tmp/b | cut -c1-260 | head -40 | sed 's/^/D   /'; done
t delivery -timeout 30m -tags testhooks ./internal/dispatch/delivery/
