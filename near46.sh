cd $TMPDIR/ow/videos-ws/packages/dispatch; W=web/src/features
P="--timeout 60000 --preload ./web/scripts/contributions/preload.ts --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts --preload @legion/test-fixtures/row-deadline"
bun test $P $W/issue-page/threads/ThreadRecord.test.tsx 2>&1 | tail -5
bun test $P $W/conversation/ConversationTab.test.tsx -t "q to the second reply in an agent's thread|Reply to the second reply in an agent|a plain reply into an agent thread|a document quote posts an issue comment|Collapse thread keeps the focus" > $TMPDIR/ow/ct46.out 2>&1; grep -E "^\(fail|pass$|fail$" $TMPDIR/ow/ct46.out | tail -20
