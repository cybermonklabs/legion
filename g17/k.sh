set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
go test -v -timeout 15m -tags testhooks ./internal/dispatch/api/tests/writes/ -run 'TestARecipientWithinItsBoundGetsItsRowAndCopyAndOnePastItHoldsNothingBack|TestAValueTooLongForAnIndexIsRefused' > /tmp/t 2>&1; c=$?
echo "D test writes exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t)"
grep -E '^ *--- FAIL' /tmp/t | cut -c1-240 | sed 's/^/D F /'
grep -vE 'cloned from|KEY FILL|^=== |^ *--- PASS' /tmp/t | cut -c1-900 | head -120 | sed 's/^/D     /'
