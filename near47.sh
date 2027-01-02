cd $TMPDIR/ow/videos-ws/packages/dispatch; W=web/src/features
P="--timeout 60000 --preload ./web/scripts/contributions/preload.ts --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts --preload @legion/test-fixtures/row-deadline"
bun test $P $W/conversation/ConversationTab.test.tsx > $TMPDIR/ow/ct47.out 2>&1; grep -E "^\(fail|pass$|fail$|^TypeError|^TestingLib|^error" $TMPDIR/ow/ct47.out | cut -c1-250 | tail -30
