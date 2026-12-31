set -u
here=$(pwd)
/work/bin/rt-npm-cache bun install --frozen-lockfile >/tmp/bi.log 2>&1 || { tail -20 /tmp/bi.log; exit 70; }
cd packages/dispatch
bun run build:contracts >/tmp/bc.log 2>&1 || { tail -20 /tmp/bc.log; exit 71; }
bun run build:web:test >/tmp/bw.log 2>&1 || { tail -20 /tmp/bw.log; exit 72; }
cp -a web/dist /tmp/web-main
( cd "$here" && git apply packages/dispatch/e2e/card-time-fix-a3b-main.patch && git status --porcelain | awk 'NR<=20' && cd packages/dispatch && bun run build:web:test >/tmp/bw-mainab.log 2>&1 && cp -a web/dist /tmp/web-mainab && cd "$here" && git apply -R packages/dispatch/e2e/card-time-fix-a3b-main.patch ) || { tail -30 /tmp/bw-mainab.log; exit 73; }
( cd "$RT_SECOND_ROOT" && git log --oneline -1 && git apply "$here/packages/dispatch/e2e/card-time-fix-a3b-card.patch" && /work/bin/rt-npm-cache bun install --frozen-lockfile >/tmp/bi3.log 2>&1 && cd packages/dispatch && bun run build:contracts >/tmp/bc3.log 2>&1 && bun run build:web:test >/tmp/bw3.log 2>&1 && cp -a web/dist /tmp/web-cardab ) || { tail -20 /tmp/bi3.log /tmp/bc3.log /tmp/bw3.log; exit 74; }
for v in main mainab cardab; do e=$(sed -n 's/.*<script type="module" crossorigin src="\([^"]*\)".*/\1/p' /tmp/web-$v/index.html); echo "dist $v entry $e bytes $(wc -c < /tmp/web-$v$e) index $(wc -c < /tmp/web-$v/index.html)"; done
export DATABASE_URL="${DATABASE_URL:-${DISPATCH_TEST_DATABASE_URL:-}}" DISPATCH_E2E_REAL_BROKER=0
export CARD_TIME_H2=1 CARD_TIME_DISTS="${CARD_TIME_DISTS:-main=/tmp/web-main,mainab=/tmp/web-mainab,cardab=/tmp/web-cardab}"
CARD_TIME_N="${CARD_TIME_N:-16}" ./node_modules/.bin/playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 --reporter=list --project=chromium e2e/card-time.e2e.ts
