set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
r() { go test -v -count=1 -timeout 15m -tags testhooks ./internal/dispatch/delivery/ -run 'TestAnItemKeepsTheClaimsOfItsWordsUntilAWholeRead' > /tmp/t 2>&1; c=$?; echo "D test $1 exit $c pass=$(grep -cE '^ +--- PASS' /tmp/t) fail=$(grep -cE '^ +--- FAIL' /tmp/t) changed=$(git diff --stat | tail -1)"; grep -E '^ *--- FAIL|_test.go:[0-9]+: |^[^ ]*\.go:[0-9]+:[0-9]+: ' /tmp/t | grep -v "cloned from" | cut -c1-300 | head -20 | sed 's/^/D   /'; git checkout -q .; }
f=internal/dispatch/delivery/reconcile_item_claims.go
r plain
sed -i "s/set own_claims_unread = false, own_words_unread = false/set own_claims_unread = false/" $f
r mark-not-cleared
sed -i "s/then i.own_cited_issues else '{}' end/then i.own_cited_issues else i.own_cited_issues end/" $f
sed -i "s/own_cited_issues = case when v_whole then/own_cited_issues = case when false then/" internal/dispatch/store/migrations/*item_claims*.up.sql internal/dispatch/delivery/item_claim_marks_sql.go
r citations-not-cleared
