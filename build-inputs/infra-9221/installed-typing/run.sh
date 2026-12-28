#!/usr/bin/env bash
set -euo pipefail
commit=9e1d917052ae092ffe0f02497e186b88c1ea3d9e
[[ $(git rev-parse HEAD) == "$commit" ]]
[[ -z $(git status --porcelain) ]]
proof=/work/restore-installed-typing
mkdir -p "$proof"
work=$(mktemp -d "$TMPDIR/restore-installed.XXXXXXXX")
mkdir -p "$work/bin"
printf 'commit=%s\ntree=%s\n' "$commit" "$(git rev-parse 'HEAD^{tree}')" | tee "$proof/inputs.txt"
sha256sum "$RT_INPUTS/full-document.e2e.ts" | tee -a "$proof/inputs.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
(cd packages/dispatch && bun ../contracts/scripts/gen-api.ts && bun run build:contracts && DISPATCH_BUILD="$commit" bun run build:web --outDir "$work/web")
for target in cmd/dispatch:dispatch cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer internal/cipher/ciphertest/requestseed:requestseed internal/testnats/cmd/natsd:natsd; do
  go -C packages/envoy build -tags testhooks -ldflags "-X main.buildCommit=$commit" -o "$work/bin/${target#*:}" "./${target%%:*}"
done
sha256sum "$work/bin/dispatch" "$work/web/index.html" | tee -a "$proof/inputs.txt"
cp "$RT_INPUTS/full-document.e2e.ts" packages/dispatch/e2e/
cd packages/dispatch
env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$work/bin/dispatch" \
  DISPATCH_E2E_ISSUER_BIN="$work/bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$work/bin" \
  DISPATCH_E2E_WEB_DIST="$work/web" TEST_UNDECLARED_OUTPUTS_DIR="$proof" DISPATCH_E2E_PROCESSES=1 \
  PLAYWRIGHT_JSON_OUTPUT_FILE="$proof/keypress.json" bunx --no-install playwright test --config e2e/playwright.config.ts \
  --project=chromium --workers=1 --retries=0 --reporter=line,json --trace=retain-on-failure --output "$proof/keypress-traces" \
  -g 'largest document keypress' e2e/full-document.e2e.ts 2>&1 | tee "$proof/keypress.log"
jq -e '.stats | .expected == 1 and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$proof/keypress.json"
python3 - "$proof/keypress.log" <<'PY'
import json
import sys
from pathlib import Path
lines = Path(sys.argv[1]).read_text().splitlines()
control = [json.loads(line.split('full-document-key ', 1)[1]) for line in lines if 'full-document-key {"key":"x"' in line]
rows = [json.loads(line.split('full-document-p90 ', 1)[1]) for line in lines if 'full-document-p90 {' in line]
assert len(control) == len(rows) == 1
value = rows[0]
assert control[0]['elapsed'] > 200 and value['bytes'] == 1048576 and len(value['samples']) == 20
assert value['p90'] == sorted(value['samples'])[17] and value['p90'] <= 200
print(json.dumps({'negative_control_ms': control[0]['elapsed'], **value}))
PY
