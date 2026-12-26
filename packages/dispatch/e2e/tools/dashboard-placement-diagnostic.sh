#!/usr/bin/env bash
set -uo pipefail
out=${TEST_UNDECLARED_OUTPUTS_DIR:?}/dashboard-placement
mkdir -p "$out"
export DISPATCH_DASHBOARD_CAPTURE_PREFIX="$out/capture"
export DISPATCH_DASHBOARD_SOURCE_BINDING="$out/binding.json"
: "${INFRA7396_DIAGNOSTIC_HEAD:?}"
export INFRA7396_BASE_HEAD=e8dbe378071892d19df03303667739bf93755eb1
bun -e 'const fs = require("node:fs"); const path = require("node:path"); const crypto = require("node:crypto");const hash = p => crypto.createHash("sha256").update(fs.readFileSync(p)).digest("hex");const walk = (root, dir = root) => fs.readdirSync(dir, {withFileTypes:true}).flatMap(e => { const p=path.join(dir,e.name); return e.isDirectory()?walk(root,p):[{path:path.relative(root,p),sha256:hash(p)}]; }).sort((a,b)=>a.path.localeCompare(b.path));fs.writeFileSync(process.env.DISPATCH_DASHBOARD_SOURCE_BINDING,JSON.stringify({baselineHead:process.env.INFRA7396_BASE_HEAD,diagnosticHead:process.env.INFRA7396_DIAGNOSTIC_HEAD,node:process.version,bun:process.versions.bun,serverSha256:hash(process.env.DISPATCH_E2E_SERVER_BIN),webDist:walk(process.env.DISPATCH_E2E_WEB_DIST),candidateSha256:hash("e2e/tools/dashboard-placement-candidate.json"),approvalsSha256:hash("e2e/tools/dashboard-placement-approvals.json"),reporterSha256:hash("e2e/tools/dashboard-placement-capture.ts"),only:"Suite discovery and pure prediction, no row bodies or new timing"},null,2)+"\n");' || exit 70
specs=(
  '(^|/)e2e/board-rolling\.multiprocess\.e2e\.ts$'
  '(^|/)e2e/coedit\.multiprocess\.e2e\.ts$'
  '(^|/)e2e/cross-build\.multiprocess\.e2e\.ts$'
  '(^|/)e2e/document-delete-outlived-room\.multiprocess\.e2e\.ts$'
  '(^|/)e2e/document-delete-stale-readers\.multiprocess\.e2e\.ts$'
  '(^|/)e2e/newer-content\.multiprocess\.e2e\.ts$'
  '(^|/)e2e/ordinary-edits-checked\.multiprocess\.e2e\.ts$'
  '(^|/)e2e/read-marker-disk-stall\.multiprocess\.e2e\.ts$'
  '(^|/)e2e/rum\.multiprocess\.e2e\.ts$'
  '(^|/)e2e/schema-switch\.multiprocess\.e2e\.ts$'
  '(^|/)e2e/task-comment-drawing\.multiprocess\.e2e\.ts$'
  '(^|/)e2e/update-refused\.multiprocess\.e2e\.ts$'
)
rc=0
env -u DISPATCH_E2E_BINARY_B -u DISPATCH_E2E_WEB_DIST_B \
  -u DISPATCH_E2E_TWO_PROCESS_WITNESS -u DISPATCH_E2E_SIGNIN \
  -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
  -u DISPATCH_E2E_LAYOUT_SHARD -u PLAYWRIGHT_JSON_OUTPUT_NAME \
  DISPATCH_E2E_DASHBOARD_SHARD=1 \
  bun run e2e:multiprocess:run -- --project=chromium --workers=1 --retries=0 --forbid-only \
  --list --reporter=./e2e/tools/dashboard-placement-capture.ts "${specs[@]}" || rc=$?
printf '%s\n' "$rc" > "$out/discovery.exit"
[ "$rc" -eq 0 ] || exit "$rc"
bun e2e/tools/dashboard-placement-capture.ts compare "$out/capture.json" \
  e2e/tools/dashboard-placement-candidate.json e2e/tools/dashboard-placement-approvals.json \
  "$out/comparison.json" || rc=$?
printf '%s\n' "$rc" > "$out/comparison.exit"
exit "$rc"
