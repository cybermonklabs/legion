cd $TMPDIR/ow/videos-ws/packages
P="--timeout 60000 --preload ./web/scripts/contributions/preload.ts --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts"
cd dispatch; W=web/src/features
for f in $W/conversation/TargetedMessageCard.test.tsx $W/refs/ReferencedBy.test.tsx $W/issue-page/threads/ThreadRecord.test.tsx $W/project/ProjectPage.test.tsx $W/inbox/DeclineControl.test.tsx $W/issue-page/details-more.test.tsx $W/conversation/ConversationTab.test.tsx $W/agent-view/use-session-switch.test.ts; do out=$(GOMEMLIMIT=1800MiB timeout 900 bun test $P $f 2>&1); echo "== $f $? $(printf '%s\n' "$out" | grep -E '^ *[0-9]+ (pass|fail)' | tr '\n' ' ')"; printf '%s\n' "$out" | grep -E '^\(fail\)|Expected|Received|^error' | cut -c1-300 | head -30; done
