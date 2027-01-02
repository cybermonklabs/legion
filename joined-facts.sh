export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
cd $TMPDIR/base; H=$(git rev-parse --short=12 HEAD); F=packages/envoy/internal/dispatch/api/issues/lists/issue_list_v2.go
one() { (cd packages/envoy; timeout 1500 go test -p 2 -tags testhooks -count=1 -v -run '^(TestTheListOfDoneIssuesCarriesTheFactsOfTheirPlans|TestEachPageReadsPlanFactsWithAPlanForItsKeys)$' ./internal/dispatch/api/tests/issuelists/ > $TMPDIR/t2/$1.log 2>&1; echo "== $1 exit $?"; grep -E "^\s*--- |^ok|^FAIL|^PASS|no tests|_test.go:[0-9]+: [^st]" $TMPDIR/t2/$1.log | cut -c1-260 | head -6); }
one facts-$H
sed -i 's|items\[index\].PlanFacts = facts\[items\[index\].Key\]|items[index].PlanFacts = facts[items[0].Key]|' $F; git diff --stat | tail -1; one facts-$H-control; git checkout -q -- $F; echo "dirty after $(git status --short | wc -l)"
