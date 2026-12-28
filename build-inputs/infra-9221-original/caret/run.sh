#!/usr/bin/env bash
set -euo pipefail
[[ $(git rev-parse HEAD) == 81c07a76289a5ccd22861a3460395345a4da6301 ]]
[[ -z $(git status --porcelain) ]]
proof=/work/caret-proof
mkdir -p "$proof"
[[ $(git rev-parse HEAD:packages/dispatch/e2e/issue-page-i.e2e.ts) == 792f003e93fd76941f7e1be1fa21a26f9a175084 ]]
{ git rev-parse HEAD 'HEAD^{tree}' HEAD:packages/dispatch/e2e/issue-page-i.e2e.ts; sha256sum "$RT_INPUTS/"*; } | tee "$proof/inputs.txt"
root=$PWD
work=$(mktemp -d "$TMPDIR/authorship.XXXXXXXX")
mkdir -p "$work/bin"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
(cd packages/dispatch && bun ../contracts/scripts/gen-api.ts && bun run build:contracts && bun run build:web:test --outDir "$work/web")
for target in cmd/dispatch:dispatch cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer internal/cipher/ciphertest/requestseed:requestseed internal/testnats/cmd/natsd:natsd; do
  go -C packages/envoy build -tags testhooks -o "$work/bin/${target#*:}" "./${target%%:*}"
done
sha256sum "$work/bin/dispatch" "$work/web/index.html" | tee -a "$proof/inputs.txt"
cd packages/dispatch
status=0
for mode in sync chunk plain; do
  if [[ $mode == plain ]]; then git show :packages/dispatch/e2e/issue-page-i.e2e.ts > e2e/issue-page-i.e2e.ts; fi
  if [[ $mode == sync ]]; then cp "$RT_INPUTS/forced.e2e.ts" e2e/issue-page-i.e2e.ts; fi
  env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
   DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$work/bin/dispatch" \
   DISPATCH_E2E_ISSUER_BIN="$work/bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$work/bin" \
   DISPATCH_E2E_WEB_DIST="$work/web" TEST_UNDECLARED_OUTPUTS_DIR="$proof" DISPATCH_E2E_PROCESSES=1 W14_HOLD="$mode" \
   PLAYWRIGHT_JSON_OUTPUT_FILE="$proof/$mode.json" node node_modules/@playwright/test/cli.js test --config=e2e/playwright.config.ts --project=firefox --project=chromium --workers=1 --retries=0 --trace=on --reporter=line,json --output="$proof/$mode-traces" --grep 'a tall staged document box makes no unnamed Tab stop' e2e/issue-page-i.e2e.ts 2>&1 | tee "$proof/$mode.log" || status=1
  jq -e '.stats | .expected==2 and .unexpected==0 and .flaky==0 and .skipped==0' "$proof/$mode.json" || status=1
done
git show :packages/dispatch/e2e/issue-page-i.e2e.ts > e2e/issue-page-i.e2e.ts
cd "$root"
git diff --exit-code --quiet
exit "$status"
