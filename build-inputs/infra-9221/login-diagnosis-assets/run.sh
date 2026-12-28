#!/usr/bin/env bash
set -euo pipefail
base=bcba0cb075ff26b6df2b0906d8777c59999e84fa
proof=/work/restore-restart-diagnosis
[[ $(git rev-parse HEAD) == "$base" && -z $(git status --porcelain) ]]
root=$PWD
inputs=$RT_INPUTS
builds=$(mktemp -d "$TMPDIR/discard-pair.XXXXXXXX")
bin=$builds/bin
mkdir -p "$proof" "$bin"
sha256sum "$inputs/"* | tee "$proof/inputs.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
(cd packages/dispatch && bun ../contracts/scripts/gen-api.ts && bun run build:contracts)

for target in cmd/dispatch:dispatch cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer \
  internal/cipher/ciphertest/requestseed:requestseed internal/testnats/cmd/natsd:natsd; do
  go -C "$root/packages/envoy" build -tags testhooks -ldflags "-X main.buildCommit=$base" -o "$bin/${target#*:}" "./${target%%:*}"
done

tree() { awk -v name="$1" '$1 == name { print $2; seen++ } END { if (seen != 1) exit 1 }' "$inputs/trees.tsv"; }
build() {
  local name=$1
  git restore --source=HEAD --staged --worktree -- .
  git apply --index "$inputs/$name.patch"
  [[ $(git write-tree) == "$(tree "$name")" ]]
  (cd packages/dispatch && DISPATCH_BUILD="$(tree "$name")" bun run build:web --outDir "$builds/$name")
}
build writer-fixed
build reader-fixed
sha256sum "$builds/"*/index.html "$bin/dispatch" | tee "$proof/builds.txt"
! cmp -s "$builds/writer-fixed/index.html" "$builds/reader-fixed/index.html"
cd packages/dispatch
cat "$inputs/restart-draft.ts" "$inputs/ownership-extra.ts" "$inputs/rollback-cases.ts" \
  "$inputs/proxy-cases.ts" "$inputs/login-diagnosis.ts" > e2e/restart-draft.multiprocess.e2e.ts
cp "$inputs/restart-witness-proxy.ts" e2e/
python3 - "$inputs" <<'PY'
from pathlib import Path
import sys
p = Path('e2e/round-robin-proxy.ts')
s = p.read_text()
for old, new in {
    '      if (pathname.includes("/_proxy/")) return answerOwn(request, pathname);': '      if (pathname === "/_restart-witness/comments") return restartWitnessControl(request);\n      if (pathname.includes("/_proxy/")) return answerOwn(request, pathname);',
    '        return forward(request, target, headers, body);': '        const observed = await restartWitnessComment(request, target, upstreamUrl(request, upstreams[target].origin, false), headers, body);\n        return observed ?? forward(request, target, headers, body);',
}.items():
    assert s.count(old) == 1, old
    s = s.replace(old, new)
p.write_text('import { restartWitnessComment, restartWitnessControl } from "./restart-witness-proxy";\n' + s)
PY

browser() {
  local label=$1 earlier="$builds/$1-b"
  shift
  mkdir "$earlier"
  ln "$bin/dispatch" "$earlier/envoy-dispatch"
  ln -s "$builds/writer-$label" "$earlier/web"
  [[ -x "$earlier/envoy-dispatch" && -r "$earlier/web/index.html" ]]
  env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
    RESTART_DRAFT_MODE=reader \
    DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$bin/dispatch" \
    DISPATCH_E2E_ISSUER_BIN="$bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$bin" \
    DISPATCH_E2E_WEB_DIST="$builds/reader-$label" DISPATCH_E2E_BINARY_B="$earlier/envoy-dispatch" \
    DISPATCH_E2E_WEB_DIST_B="$earlier/web" TEST_UNDECLARED_OUTPUTS_DIR="$proof" \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$proof/$label.json" \
    bun run e2e:multiprocess:run -- --project=chromium --workers=1 --retries=0 \
    --reporter=line,json --trace=retain-on-failure --output "$proof/$label" "$@" \
    e2e/restart-draft.multiprocess.e2e.ts 2>&1 | tee "$proof/$label.log"
}
status=0
browser fixed --grep 'proxy witness firefox hold explicit Retry|proxy witness restart login order|login recovery follows the first returning tab' || status=$?
jq -e '.stats | (.expected + .unexpected) == 5 and .skipped == 0 and .flaky == 0' "$proof/fixed.json"
exit "$status"
