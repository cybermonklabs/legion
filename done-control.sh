# done-control.sh: c-done's negative control at the head $TMPDIR/base stands on. Uses the web/dist that checks-next.sh left.
export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin PLAYWRIGHT_BROWSERS_PATH=/legion/scratch/cache/ms-playwright
cd $TMPDIR/base; H=$(git rev-parse --short=12 HEAD); F=packages/envoy/internal/dispatch/api/issues/lists/issue_list_v2.go
sed -i 's|items\[index\].PlanFacts = facts\[items\[index\].Key\]|items[index].PlanFacts = facts[items[0].Key]|' $F; git diff --stat | tail -1
(cd packages/dispatch; timeout 900 bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 e2e/steps.e2e.ts -g "the address of Finished opens Done" > $TMPDIR/t2/done-$H-control.log 2>&1; echo "== c-done control exit $?"; sed 's/\x1b\[[0-9;]*m//g' $TMPDIR/t2/done-$H-control.log | grep -E "✓|✘|passed|failed|Error:|Expected|Received" | grep -v '^{' | cut -c1-200 | head -9)
git checkout -q -- $F; echo "dirty after: $(git status --short | wc -l)"
