set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
t() { n=$1; shift; go test -v "$@" > /tmp/t 2>&1; c=$?; echo "D test $n exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t) skip=$(grep -cE '^--- SKIP' /tmp/t)"; grep -E '^(ok|FAIL|panic)|^ *--- FAIL' /tmp/t | cut -c1-240 | head -90 | sed 's/^/D   /'; if [ $c != 0 ]; then grep -E '_test.go:[0-9]+: |^[^ ]*\.go:[0-9]+:[0-9]+: |DATA RACE' /tmp/t | grep -v "cloned from\|KEY FILL" | cut -c1-600 | head -150 | sed 's/^/D     /'; fi; }
t migration -timeout 10m -tags testhooks ./internal/dispatch/delivery/ -run 'TheOldDeliveryRecord|TheDatabaseHoldsTheClaims|TheItemClaimTriggersLock|ADrainTakesNoMore|AProjectsDefaultRepository|AMovedIssueFinds'
for g in "" twobuild; do go vet -tags "$g" ./internal/dispatch/... ./cmd/dispatch/ > /tmp/b 2>&1; echo "D vet [$g] exit $?"; grep -v "^go: \|^#" /tmp/b | cut -c1-260 | head -40 | sed 's/^/D   /'; done
for g in testhooks ""; do go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run --timeout 30m --config ../../.golangci.yml --enable-only unused --build-tags "$g" ./internal/dispatch/delivery/... ./internal/dispatch/store/... ./internal/dispatch/api/... ./cmd/dispatch/... > /tmp/l 2>&1; echo "D unused [$g] exit $?"; grep "(unused)" /tmp/l | cut -c1-240 | head -80 | sed 's/^/D   /'; done
