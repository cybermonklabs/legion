set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
r() { go test -v -count=1 -timeout 15m -tags testhooks ./internal/dispatch/delivery/ -run 'TestAnItemKeepsTheClaimsOfItsWordsUntilAWholeRead' > /tmp/t 2>&1; c=$?; echo "D test $1 exit $c pass=$(grep -cE '^ +--- PASS' /tmp/t) fail=$(grep -cE '^ +--- FAIL' /tmp/t) changed=$(git diff --stat | tail -1)"; grep -E '^ *--- FAIL|_test.go:[0-9]+: |^[^ ]*\.go:[0-9]+:[0-9]+: ' /tmp/t | grep -v "cloned from" | cut -c1-300 | head -20 | sed 's/^/D   /'; git checkout -q .; }
r plain
f=internal/dispatch/delivery/reconcile_item_claims.go
sed -i "s/set own_claims_unread = false, own_words_unread = false/set own_claims_unread = false/" $f
r mark-not-cleared
sed -i "s/select own_cited_issues, true from kept/select '{}'::text[], true from kept/" internal/dispatch/delivery/item_claim_query.go internal/dispatch/store/migrations/*.up.sql
r kept-citations-ignored
