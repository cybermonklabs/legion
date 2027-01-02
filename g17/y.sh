set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
r() { go test -v -count=3 -timeout 15m -tags testhooks ./internal/dispatch/delivery/ -run 'TestAnItemKeepsTheClaimsOfItsWordsUntilAWholeRead|Unread|Removal' > /tmp/t 2>&1; c=$?; echo "D test $1 exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t)"; grep -E '^ *--- FAIL|_test.go:[0-9]+: |^[^ ]*\.go:[0-9]+:[0-9]+: ' /tmp/t | cut -c1-300 | sort | uniq -c | head -30 | sed 's/^/D   /'; }
go vet -tags testhooks ./internal/dispatch/delivery/; echo "D vet exit $?"
r fixed
f=internal/dispatch/delivery/reconcile_item_claims.go
grep -c "then i.own_cited_issues else '{}' end" $f | sed 's/^/D mutated lines: /'
sed -i "s/then i.own_cited_issues else '{}' end/then i.own_cited_issues else i.own_cited_issues end/" $f
r control
