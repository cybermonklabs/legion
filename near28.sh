cd $LEGION_WORKSPACE; G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git"
bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1
(cd packages/contracts && bun run gen:go 2>&1 | tail -1; bun run gen:api 2>&1 | tail -1)
(cd packages/dispatch && bun run contributions 2>&1 | tail -1)
echo "== changed by the generators"; jj diff --name-only | head
bash $TMPDIR/ow/types3.sh 2>&1 | tail -12
cd packages/dispatch
P="--parallel=1 --timeout 60000 --preload ./web/scripts/contributions/preload.ts --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts --preload @legion/test-fixtures/row-deadline"
F=web/src/features
for s in "$F/issue-page/timeline" "$F/issue-page/plan-filter $F/issue-page/page-words.test.ts" "$F/conversation $F/conversation-tree $F/inbox/ThreadBody.mention-delivery.test.tsx" "$F/issue-page/threads" "$F/inbox/AskCard.test.tsx $F/inbox/AskFrameHead.test.tsx $F/inbox/ReadingPane.test.tsx $F/inbox/check-ins web/src/components"; do echo "== $s"; bun test $P $s 2>&1 | grep -E "^\(fail\)|^ +[0-9]+ (pass|fail)|^error" | tail -12 | cut -c1-240; done
