cd $LEGION_WORKSPACE
bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1
bash $TMPDIR/ow/types3.sh 2>&1 | tail -12
(cd packages/contracts && echo "== contracts" && bun test src/actor-label.test.ts 2>&1 | grep -E "^\(fail\)|^ +[0-9]+ (pass|fail)|^error" | cut -c1-240)
(cd packages/envoy-client && echo "== envoy-client" && bun test src/__tests__/actor-text.test.ts src/__tests__/ask-comparison.test.ts src/__tests__/dispatch-answer.test.ts src/__tests__/dispatch-review.test.ts src/__tests__/session-answers.test.ts src/__tests__/session-answers-takes.test.ts src/__tests__/dispatch-command-surface.test.ts 2>&1 | grep -E "^\(fail\)|^ +[0-9]+ (pass|fail)|^error" | cut -c1-240)
echo "== prompts"; go -C packages/daemon test ./internal/prompts/... 2>&1 | tail -12 | cut -c1-240
cd packages/dispatch
P="--parallel=1 --timeout 60000 --preload ./web/scripts/contributions/preload.ts --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts --preload @legion/test-fixtures/row-deadline"
F=web/src/features
for s in "$F/activity/EventBody.test.tsx" "$F/inbox/Inbox.test.tsx" "$F/inbox/Inbox.reading-view.test.tsx $F/inbox/ThreadBody.test.tsx" "$F/inbox/Inbox.done.test.tsx $F/inbox/Inbox.control-keys.test.tsx $F/inbox/Inbox.dismissed-window.test.tsx $F/inbox/Inbox.split-width.test.tsx $F/inbox/InboxDrawer.test.tsx $F/inbox/InboxGroups.test.tsx" "$F/agent-view"; do echo "== $s"; bun test $P $s 2>&1 | grep -E "^\(fail\)|^ +[0-9]+ (pass|fail)|^error" | tail -12 | cut -c1-240; done
