cd $LEGION_WORKSPACE/packages/dispatch
P="--parallel=1 --timeout 60000 --preload ./web/scripts/contributions/preload.ts --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts --preload @legion/test-fixtures/row-deadline"
C=web/src/features/conversation/CommentDeliveryList.tsx
T="web/src/features/inbox/AskThread.test.tsx"
t() { bun test $P "$@" 2>&1 | grep -E "^\((fail|pass)\).*Retry|^\(fail\)|^ +[0-9]+ (pass|fail)|^error|Received" | cut -c1-260 | tail -12; }
cp $C $TMPDIR/ow/cdl.new; sed -i 's/? deliveryCauseText(delivery.error)/? delivery.error/' $C; echo "== without the repair"; t $T; cp $TMPDIR/ow/cdl.new $C; echo "== with it"; t $T
echo "== the other users of the line"; t web/src/features/issue-page/threads web/src/features/conversation web/src/features/conversation-tree web/src/features/inbox/ThreadBody.mention-delivery.test.tsx
cd $LEGION_WORKSPACE && node_modules/.bin/biome check --diagnostic-level=warn packages/dispatch/$C packages/dispatch/$T 2>&1 | tail -4
