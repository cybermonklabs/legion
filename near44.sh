cd $TMPDIR/ow/videos-ws/packages
run() { local d=$1; shift; for f in "$@"; do out=$(cd "$d" && timeout 600 bun test "$f" 2>&1); c=$?; echo "== $d $f exit $c: $(printf '%s\n' "$out" | grep -E '^ *[0-9]+ (pass|fail)' | tr '\n' ' ')"; [ $c -ne 0 ] && printf '%s\n' "$out" | grep -vE '^\(pass\)' | grep -E '\(fail\)|^error|Expected|Received|^[+-] |is not defined|Cannot' | cut -c1-260 | head -60; done; }
run contracts src/dispatch-tools.test.ts src/failed-send-text.test.ts
run envoy-client src/__tests__/delivery.test.ts src/__tests__/dispatch-as-of.test.ts src/__tests__/related-check.test.ts src/__tests__/session-answers-takes.test.ts src/__tests__/session-answers.test.ts src/__tests__/typed-shell.test.ts src/__tests__/shell-host-smoke.test.ts src/__tests__/dispatch-execute.test.ts
W=web/src/features
run dispatch $W/conversation/delivery.test.ts $W/conversation/TargetedMessageCard.test.tsx $W/refs/ReferencedBy.test.tsx $W/issue-page/threads/ThreadRecord.test.tsx $W/issue-page/threads/ThreadRow.test.tsx $W/project/ProjectPage.test.tsx $W/inbox/DeclineControl.test.tsx $W/issue-page/details-more.test.tsx $W/conversation/ConversationTab.test.tsx $W/agent-view/send-status.test.ts $W/agent-view/use-session-switch.test.ts $W/issue-page/timeline $W/issue/event-description.test.ts $W/conversation-tree/views
run claude-envoy tests/codex-shell-delivery.test.ts tests/answers-hook.test.ts
run pi-envoy src/typed-shell.test.ts src/pi-shell-adapter.test.ts extensions/session-surface-omp.test.ts
