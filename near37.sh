cd $LEGION_WORKSPACE
bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1
(cd packages/contracts && bun run gen:go 2>&1 | tail -1; bun run gen:api 2>&1 | tail -1)
(cd packages/dispatch && bun run contributions 2>&1 | tail -1)
echo "== changed by the generators"; jj diff --stat | cat | cut -c1-200
bash $TMPDIR/ow/types3.sh 2>&1 | tail -12
for p in contracts envoy-client; do echo "== typecheck $p"; (cd packages/$p && bun run typecheck 2>&1 | tail -3 | cut -c1-240); done
(cd packages/envoy-client && echo "== envoy-client" && bun test $(grep -rl "merge-bot-shadow\|mergeBotShadow" src/__tests__ --include=*.test.ts) src/__tests__/dispatch-command-surface.test.ts src/__tests__/ask-comparison.test.ts 2>&1 | grep -E "^\(fail\)|^ +[0-9]+ (pass|fail)|^error" | cut -c1-240)
echo "== format"; for f in packages/envoy-client/src/dispatch-commands/merge-bot-shadow.ts packages/envoy-client/src/__tests__/ask-comparison.test.ts packages/dispatch/web/src/features/inbox/Inbox.tsx; do node_modules/.bin/biome format --stdin-file-path="$f" < "$f" | cmp -s - "$f" && echo "ok $f" || echo "not formatted $f"; done
gofmt -l packages/envoy/internal/dispatch/api/issues packages/envoy/internal/dispatch/toolspec
