cd $LEGION_WORKSPACE
bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1
(cd packages/contracts && bun run gen:go 2>&1 | tail -1; bun run gen:api 2>&1 | tail -1)
(cd packages/dispatch && bun run contributions 2>&1 | tail -1)
echo "== changed by the generators"; jj diff --stat | cat | cut -c1-200
bash $TMPDIR/ow/types3.sh 2>&1 | tail -12
(cd packages/envoy-client && echo "== envoy-client" && bun test src/__tests__/dispatch-command-surface.test.ts src/__tests__/actor-text.test.ts src/__tests__/dispatch-proxy.test.ts 2>&1 | grep -E "^\(fail\)|^ +[0-9]+ (pass|fail)|^error" | cut -c1-240)
echo "== toolspec"; go -C packages/envoy test ./internal/dispatch/toolspec/ 2>&1 | tail -5 | cut -c1-240
