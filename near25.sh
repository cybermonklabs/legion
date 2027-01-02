cd $LEGION_WORKSPACE/packages/dispatch
P="--parallel=1 --timeout 60000 --preload ./web/scripts/contributions/preload.ts --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts --preload @legion/test-fixtures/row-deadline"
for s in web/src/features/inbox web/src/features/project/DocumentList.test.tsx web/src/features/issue-threads "web/src/features/issue-page/IssueMargin.test.tsx web/src/features/issue-page/IssueHeader.test.tsx web/src/__tests__/ask-card.test.tsx" web/src/components; do echo "== $s"; bun test $P $s 2>&1 | grep -E "^\(fail\)|^ +[0-9]+ (pass|fail)|^error" | tail -12; done
cd ../envoy-client; echo "== commands"; bun test --timeout 120000 src/__tests__/dispatch-command-surface.test.ts 2>&1 | grep -E "^\(fail\)|^ +[0-9]+ (pass|fail)|^error" | tail
cd ../dispatch; bash $TMPDIR/ow/types3.sh 2>&1 | tail -6
