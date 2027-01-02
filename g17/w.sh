set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
t() { n=$1; shift; go test -v "$@" 2>&1 | tee /tmp/t | grep --line-buffered -E '^ *--- FAIL' | sed -u "s/^/D F $n /"; c=${PIPESTATUS[0]}; echo "D test $n exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t) skip=$(grep -cE '^--- SKIP' /tmp/t)"; grep -E '^(ok|FAIL|panic)|^	+Test|running tests' /tmp/t | cut -c1-240 | head -90 | sed 's/^/D   /'; if [ $c != 0 ]; then grep -E '_test.go:[0-9]+: |^[^ ]*\.go:[0-9]+:[0-9]+: |DATA RACE' /tmp/t | grep -v "cloned from\|KEY FILL" | cut -c1-600 | head -200 | sed 's/^/D     /'; fi; }
go build ./... > /tmp/b 2>&1; echo "D build exit $?"; grep -v "^go: " /tmp/b | head -60 | sed 's/^/D   /'
bad=0; for g in testhooks "" twobuild "testhooks multiprocess"; do go vet -tags "$g" ./... > /tmp/b 2>&1; c=$?; bad=$((bad+c)); echo "D vetall [$g] exit $c"; grep -v "^go: \|^#" /tmp/b | cut -c1-260 | head -60 | sed 's/^/D   /'; done
[ $bad = 0 ] || exit 0
t drops -timeout 15m -tags testhooks ./internal/dispatch/store/ -run 'DropsOfTheDeliveryRecord|NamesTheDeliveryRecord|TakeNoAccessExclusiveLock|WritesAgainWhatAnotherWrote|SQLFunctions|StandingTables|KeyFill|RetiredInd|RowSecurityClasses|PersonNodes|ListenerTriggers|ItemSearchIndexes|TurnPassing'
t delivery -timeout 20m -tags testhooks ./internal/dispatch/delivery/
t storetest -timeout 15m -tags testhooks ./internal/dispatch/store/storetest/ ./internal/dispatch/store/advisorystore/
t api -timeout 30m -tags testhooks ./internal/dispatch/api/tests/issues/ ./internal/dispatch/api/tests/legion/ ./internal/dispatch/api/delivery/ ./internal/dispatch/api/core/...
