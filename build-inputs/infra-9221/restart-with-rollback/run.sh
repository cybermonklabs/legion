#!/usr/bin/env bash
set -euo pipefail
[[ $(git rev-parse HEAD) == bcba0cb075ff26b6df2b0906d8777c59999e84fa && $(git rev-parse HEAD^{tree}) == 58285d51d6be9accc9fc51c1dd4b714d16348537 ]]
[[ $(git -C "$RT_SECOND_ROOT" rev-parse HEAD) == 9e1d917052ae092ffe0f02497e186b88c1ea3d9e ]]
[[ -z $(git status --porcelain) ]]
proof=/work/restore-restart-d57
mkdir -p "$proof"
sha256sum "$RT_INPUTS/"* | tee "$proof/inputs.txt"
root=$PWD
inputs=$RT_INPUTS
evidence=$proof
inputs_manifest="$proof/inputs.txt"
mode=reader
work=$(mktemp -d "$TMPDIR/restart-pair.XXXXXXXX")
bin=$work/bin
mkdir -p "$bin" "$work/b"
: "${DISPATCH_TEST_DATABASE_URL:?}"
[[ -z ${PLAYWRIGHT_BASE_URL:-} && -z ${DISPATCH_E2E_REUSE_SERVERS:-} ]]
printf '%s  %s\n' 51cd59676d089df2ac70ad4d0ab137cd2c720a965702bd3367b6a5e82aaec87b "$inputs/restart-draft.ts" | sha256sum -c -
commit_a=bcba0cb075ff26b6df2b0906d8777c59999e84fa
commit_b=9e1d917052ae092ffe0f02497e186b88c1ea3d9e
git -C "$RT_SECOND_ROOT" archive --format=tar.gz --output="$work/control-b.tar.gz" "$commit_b"
/work/bin/rt-npm-cache bash "$root/packages/envoy/scripts/build-dispatch-build.sh" --commit "$commit_b" --archive "$work/control-b.tar.gz" --out "$work/control-b"
[[ $(<"$work/control-b/COMMIT") == "$commit_b" ]]
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
(cd packages/dispatch && bun ../contracts/scripts/gen-api.ts && bun run build:contracts && DISPATCH_BUILD="$commit_a" bun run build:web --outDir "$work/control-a")
for target in cmd/dispatch:dispatch cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer \
  internal/cipher/ciphertest/requestseed:requestseed internal/testnats/cmd/natsd:natsd; do
  go -C "$root/packages/envoy" build -tags testhooks -ldflags "-X main.buildCommit=$commit_a" -o "$bin/${target#*:}" "./${target%%:*}"
done

cp "$bin/dispatch" "$work/b/envoy-dispatch"
dispatch=$root/packages/dispatch
cat "$inputs/restart-draft.ts" "$inputs/ownership-extra.ts" "$inputs/rollback-cases.ts" > "$dispatch/e2e/restart-draft.multiprocess.e2e.ts"
[[ -x /usr/lib/postgresql/18/bin/initdb && -x "$work/b/envoy-dispatch" ]]
printf 'red_A=%s\nred_B=%s\n' "$commit_a" "$commit_b" | tee -a "$inputs_manifest"
sha256sum "$work/control-a/index.html" "$work/control-b/web/index.html" "$bin/dispatch" "$work/control-b/envoy-dispatch" | tee -a "$inputs_manifest"
cd "$dispatch"
env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
  RESTART_DRAFT_MODE=control \
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  DISPATCH_E2E_SERVER_BIN="$bin/dispatch" DISPATCH_E2E_ISSUER_BIN="$bin/dev-oidc-issuer" \
  DISPATCH_E2E_BROKER_BIN_DIR="$bin" DISPATCH_E2E_WEB_DIST="$work/control-a" \
  DISPATCH_E2E_BINARY_B="$work/control-b/envoy-dispatch" DISPATCH_E2E_WEB_DIST_B="$work/control-b/web" \
  TEST_UNDECLARED_OUTPUTS_DIR="$evidence" PLAYWRIGHT_JSON_OUTPUT_FILE="$evidence/red.json" \
  bun run e2e:multiprocess:run -- --project=chromium --workers=1 --retries=0 \
    --grep "keyed document comment and editor text through reload" --reporter=line,json --output "$evidence/red" e2e/restart-draft.multiprocess.e2e.ts \
    2>&1 | tee "$evidence/red.log"
jq -e '.stats | .expected == 1 and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$proof/red.json"
grep -F 'control-fails-restart-contract' "$proof/red.log"
cd "$root"
git apply --index "$inputs/writer.patch"
writer=$(git write-tree)
[[ $writer == 3a0e07f05948f83f6b287b12f4187a3c8c0b3f6e ]]
printf 'writer=%s\n' "$writer" | tee -a "$inputs_manifest"
sha256sum -c "$inputs/writer.sha256" | tee "$proof/writer.log"
(cd packages/dispatch && DISPATCH_BUILD="$writer" bun run build:web --outDir "$work/b/web")
git apply --index "$inputs/reader.patch"
reader=$(git write-tree)
[[ $reader == 34b730b0d82ec9f806e854c785e638517be18cd3 ]]
printf 'reader=%s\n' "$reader" | tee -a "$inputs_manifest"
sha256sum -c "$inputs/reader.sha256" | tee "$proof/reader.log"
(cd packages/dispatch && DISPATCH_BUILD="$reader" bun run build:web)
dist=$root/packages/dispatch/web/dist
sha256sum "$dist/index.html" "$work/b/web/index.html" | tee -a "$inputs_manifest"
! cmp -s "$dist/index.html" "$work/b/web/index.html"
cd "$dispatch"
set +e
env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
  RESTART_DRAFT_MODE="$mode" \
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin \
  DISPATCH_E2E_SERVER_BIN="$bin/dispatch" DISPATCH_E2E_ISSUER_BIN="$bin/dev-oidc-issuer" \
  DISPATCH_E2E_BROKER_BIN_DIR="$bin" DISPATCH_E2E_WEB_DIST="$dist" \
  DISPATCH_E2E_BINARY_B="$work/b/envoy-dispatch" DISPATCH_E2E_WEB_DIST_B="$work/b/web" \
  TEST_UNDECLARED_OUTPUTS_DIR="$evidence" PLAYWRIGHT_JSON_OUTPUT_FILE="$evidence/playwright.json" \
  bun run e2e:multiprocess:run -- --project=chromium --workers=1 --retries=0 \
    --reporter=line,json --output "$evidence/playwright" e2e/restart-draft.multiprocess.e2e.ts \
    2>&1 | tee "$evidence/browser.log"
statuses=("${PIPESTATUS[@]}")
result=${statuses[0]}
set -e
printf 'browser_exit=%s\n' "$result" | tee -a "$inputs_manifest"
[[ ${statuses[1]} == 0 ]] || exit 1
if [[ "$result" == 0 ]]; then
  jq -e '.stats | .expected == 16 and .unexpected == 0 and .skipped == 0 and .flaky == 0' \
    "$evidence/playwright.json" >/dev/null
fi
unit=0
bun run test:web web/src/features/inbox/draft-store.test.ts web/src/features/writes/write-storage.test.ts web/src/features/writes/write-store.test.ts web/src/features/writes/PendingWritesIndicator.test.tsx 2>&1 | tee "$proof/units.log" || unit=1
[[ $result == 0 && $unit == 0 ]]
