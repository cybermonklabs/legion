set -u; env | grep -iE 'DSN|DATABASE|POSTGRES|PG_' | sed 's/=.*//' | tr '\n' ' '; echo; P=${DISPATCH_TEST_DATABASE_URL:-${LEGION_TEST_PG_DSN:-}}; export DISPATCH_TEST_DATABASE_URL=$P BROKER_TEST_DATABASE_URL=${BROKER_TEST_DATABASE_URL:-$P}; F=packages/envoy/internal/dispatch/api/issues/lists/issue_list_v2.go
one() { (cd packages/envoy; go test -tags testhooks -count=1 -v -run '^(TestTheListOfDoneIssuesCarriesTheFactsOfTheirPlans|TestEachPageReadsPlanFactsWithAPlanForItsKeys)$' ./internal/dispatch/api/tests/issuelists/); }
git rev-parse HEAD; one; A=$?; echo "## facts exit $A"
sed -i 's|items\[index\].PlanFacts = facts\[items\[index\].Key\]|items[index].PlanFacts = facts[items[0].Key]|' $F; git diff --stat; one; B=$?; echo "## facts control exit $B"; [ $A = 0 ] && [ $B != 0 ]
