cd $LEGION_WORKSPACE
bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1
(cd packages/contracts && bun run gen:go 2>&1 | tail -1; bun run gen:api 2>&1 | tail -1)
(cd packages/dispatch && bun run contributions 2>&1 | tail -1)
echo "== changed by the generators"; jj diff --stat | cat | cut -c1-200
bash $TMPDIR/ow/types3.sh 2>&1 | tail -12
cd packages/dispatch; f=web/src/features/issue-page/NodeRow.tsx; ../../node_modules/.bin/biome format --stdin-file-path="$f" < "$f" | cmp -s - "$f" && echo "ok $f" || echo "not formatted $f"
P="--parallel=1 --timeout 60000 --preload ./web/scripts/contributions/preload.ts --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts --preload @legion/test-fixtures/row-deadline"
echo "== NodeRow"; bun test $P web/src/features/issue-page/NodeRow.drawn.test.tsx 2>&1 | grep -E "^\(fail\)|^ +[0-9]+ (pass|fail)|^error" | tail -12 | cut -c1-240
