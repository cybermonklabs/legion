set -x
OLD=$RT_SECOND_ROOT
NEW=$(pwd)
mkdir -p /work/out/rows
build() {
  cd "$1"
  /work/bin/rt-npm-cache bun install --frozen-lockfile | tail -2
  (cd packages/contracts && bun run gen:api) | tail -2
  (cd packages/dispatch && bun run build:contracts && bun run build:web:test) | tail -2
  (cd packages/envoy && go build -tags testhooks -o ./dispatch-rows ./cmd/dispatch)
  ls -la packages/envoy/dispatch-rows packages/dispatch/web/dist/index.html
}
build "$OLD"
build "$NEW"
git -C "$OLD" log -1 --format='OLD %H %s'; git -C "$NEW" log -1 --format='NEW %H %s'
cd "$NEW"/packages/dispatch
mv e2e/scratch-rows/same-rows-scratch.e2e.ts e2e/same-rows-scratch.e2e.ts
sed -i 's/^const THREADS = 1_125;/const THREADS = 5_555;/; s/^const REPLIES = 2_025;/const REPLIES = 9_999;/' e2e/conversation-large-seed.ts
grep -n '^const THREADS\|^const REPLIES ' e2e/conversation-large-seed.ts
unset DATABASE_URL
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin SAME_ROWS_OLD="$OLD" SAME_ROWS_NEW="$NEW" SAME_ROWS_OUT=/work/out/rows
bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --reporter=list --output /work/out/rows/pw same-rows-scratch; status=$?
echo "ROWS exit $status"
exit $status
