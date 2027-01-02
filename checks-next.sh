# checks-next.sh <dist>: c-facts with its control, then c-done, at the head that $TMPDIR/base stands on
export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/cache/ms-playwright
cd $TMPDIR/base; H=$(git rev-parse --short=12 HEAD); echo "head $H dirty $(git status --short | wc -l) dist $(cut -c1-12 $1/COMMIT)"; F=packages/envoy/internal/dispatch/api/issues/lists/issue_list_v2.go
one() { (cd packages/envoy; timeout 1500 go test -p 2 -tags testhooks -count=1 -v -run '^(TestTheListOfDoneIssuesCarriesTheFactsOfTheirPlans|TestEachPageReadsPlanFactsWithAPlanForItsKeys)$' ./internal/dispatch/api/tests/issuelists/ > $TMPDIR/t2/$1.log 2>&1; echo "== $1 exit $?"; grep -E "^\s*--- |^ok|^FAIL|^PASS|no tests|_test.go:[0-9]+: [^st]" $TMPDIR/t2/$1.log | cut -c1-260 | head -8); }
one facts-$H
sed -i 's|items\[index\].PlanFacts = facts\[items\[index\].Key\]|items[index].PlanFacts = facts[items[0].Key]|' $F; git diff --stat | tail -1; one facts-$H-control; git checkout -q -- $F
(cd packages/dispatch; rm -rf web/dist; cp -r $1 web/dist; rm web/dist/COMMIT; timeout 900 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 e2e/steps.e2e.ts -g "the address of Finished opens Done" > $TMPDIR/t2/done-$H.log 2>&1; echo "== c-done exit $?"; grep -E "✓|✘|passed|failed" $TMPDIR/t2/done-$H.log | grep -v '^{' | tail -3 | cut -c1-250)
echo "dirty after: $(git status --short | wc -l)"
