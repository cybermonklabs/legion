set -u
(bun install --frozen-lockfile > /tmp/i 2>&1; echo "W install exit $?"; tail -2 /tmp/i | sed 's/^/W   /')
for p in contracts dispatch; do (cd packages/$p; bun run typecheck > /tmp/o 2>&1; echo "W typecheck $p exit $?"; grep -E "error TS|: error" /tmp/o | head -20 | sed 's/^/W   /'); done
(cd packages/contracts; bun test --timeout 20000 --preload @legion/test-fixtures/row-deadline src/live.test.ts > /tmp/o 2>&1; echo "W test live exit $?"; grep -E "^ *[0-9]+ (pass|fail)|^\(fail\)" /tmp/o | sed 's/^/W   /')
(cd packages/dispatch; bun run test:web web/src/api/legion-issue.test.ts web/src/api/live-socket.test.ts web/src/features/issue-page/LegionBlock.test.tsx web/src/features/issue-page/details-more.test.tsx > /tmp/o 2>&1; echo "W test web exit $?"; grep -E "^ *[0-9]+ (pass|fail)|^\(fail\)" /tmp/o | sed 's/^/W   /')
bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/dispatch/ packages/contracts/ > /tmp/o 2>&1; echo "W biome exit $?"; tail -5 /tmp/o | sed 's/^/W   /'
