#!/usr/bin/env bash
set -euo pipefail
base=bcba0cb075ff26b6df2b0906d8777c59999e84fa
writer=3a0e07f05948f83f6b287b12f4187a3c8c0b3f6e
reader=34b730b0d82ec9f806e854c785e638517be18cd3
[[ $(git rev-parse HEAD) == "$base" && $(git rev-parse HEAD^{tree}) == 58285d51d6be9accc9fc51c1dd4b714d16348537 ]]
[[ -z $(git status --porcelain) ]]
root=$PWD
proof=/work/restore-native-links-d57
inputs=$RT_INPUTS
work=$(mktemp -d "$TMPDIR/native-links.XXXXXXXX")
bin=$work/bin
mkdir -p "$proof" "$bin"
sha256sum "$inputs/"* | tee "$proof/inputs.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
(cd packages/dispatch && bun ../contracts/scripts/gen-api.ts && bun run build:contracts && bun run build:web:test --outDir "$work/base")
for target in cmd/dispatch:dispatch cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer \
  internal/cipher/ciphertest/requestseed:requestseed internal/testnats/cmd/natsd:natsd; do
  go -C "$root/packages/envoy" build -tags testhooks -ldflags "-X main.buildCommit=$base" -o "$bin/${target#*:}" "./${target%%:*}"
done
[[ -x /usr/lib/postgresql/18/bin/initdb ]]

git apply --index "$inputs/writer.patch"
[[ $(git write-tree) == "$writer" ]]
sha256sum -c "$inputs/writer.sha256" | tee "$proof/writer.log"
git apply --index "$inputs/reader.patch"
[[ $(git write-tree) == "$reader" ]]
sha256sum -c "$inputs/reader.sha256" | tee "$proof/reader.log"
(cd packages/dispatch && DISPATCH_BUILD="$reader" bun run build:web:test --outDir "$work/reader")
printf 'base=%s\nwriter=%s\nreader=%s\n' "$base" "$writer" "$reader" | tee -a "$proof/inputs.txt"
sha256sum "$work/base/index.html" "$work/reader/index.html" "$bin/dispatch" | tee -a "$proof/inputs.txt"
! cmp -s "$work/base/index.html" "$work/reader/index.html"

cd packages/dispatch
[[ $(git hash-object e2e/links.e2e.ts) == 55f42eb071f6bcdb97cd2d224a3ca542673bf0ba ]]
[[ $(git hash-object e2e/comment-focus.e2e.ts) == b5eded6a9b86cffa3023d36a09f015a37cf55e97 ]]
cp "$inputs/editor-open-link-remap.e2e.ts" "$inputs/remaining-links.e2e.ts" e2e/

browser() {
  local dist=$1 label=$2
  shift 2
  env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
    -u DISPATCH_E2E_BINARY_B -u DISPATCH_E2E_WEB_DIST_B DISPATCH_E2E_PROCESSES=1 \
    DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$bin/dispatch" \
    DISPATCH_E2E_ISSUER_BIN="$bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$bin" \
    DISPATCH_E2E_WEB_DIST="$dist" TEST_UNDECLARED_OUTPUTS_DIR="$proof" \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$proof/$label.json" \
    bunx --no-install playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 \
      --reporter=line,json --trace=retain-on-failure --output "$proof/$label" "$@" 2>&1 | tee "$proof/$label.log"
}

status=0
if browser "$work/base" base-control --project=chromium e2e/links.e2e.ts e2e/comment-focus.e2e.ts \
  --grep 'in the spec the reader edits, a plain click opens each link|at 1440x900 each new comment'; then status=1; fi
jq -e '.stats | .unexpected == 2 and .expected == 0 and .skipped == 0 and .flaky == 0' "$proof/base-control.json" || status=1
grep -F 'in the editable spec, a click on the web link: no new page opened within' "$proof/base-control.log" || status=1
grep -F 'Escape in the empty box: the editor has the focus' "$proof/base-control.log" || status=1

cp e2e/links.e2e.ts "$work/link-fixture"
cp e2e/comment-focus.e2e.ts "$work/focus-fixture"
cat "$inputs/blocked-links.ts" >> e2e/links.e2e.ts
cat "$inputs/blocked-comment-focus.ts" >> e2e/comment-focus.e2e.ts
if browser "$work/reader" planted-control --project=chromium --project=iphone e2e/links.e2e.ts e2e/comment-focus.e2e.ts \
  --grep 'in the past version, a plain click opens|on a phone, a tap on a dispatch|in the past version, Tab reaches|at 1440x900 each new comment'; then status=1; fi
jq -e '.stats | .unexpected == 4 and .expected == 0 and .skipped == 0 and .flaky == 0' "$proof/planted-control.json" || status=1
grep -F 'a click on the web link: no new page opened within' "$proof/planted-control.log" || status=1
grep -F 'a tap on the link moves the page to the other issue' "$proof/planted-control.log" || status=1
grep -F "Tab reaches the web link, the dispatch:// link and the bare key's title in turn" "$proof/planted-control.log" || status=1
grep -E 'caret .*comment|comment box .*focus|toBeFocused\(' "$proof/planted-control.log" || status=1
cp "$work/link-fixture" e2e/links.e2e.ts
cp "$work/focus-fixture" e2e/comment-focus.e2e.ts
git diff --exit-code -- e2e/links.e2e.ts e2e/comment-focus.e2e.ts

browser "$work/reader" editor-runtime --project=chromium --project=firefox --project=iphone \
  e2e/links.e2e.ts e2e/comment-focus.e2e.ts e2e/editor-open-link-remap.e2e.ts e2e/remaining-links.e2e.ts \
  --grep 'k-link-click|k-link-keys|k-comment-focus|pointer navigation in' || status=1
jq -e '.stats | (.expected + .unexpected) == 49 and .skipped == 0 and .flaky == 0' "$proof/editor-runtime.json" || status=1
printf 'browser_exit=%s\n' "$status" | tee -a "$proof/inputs.txt"
exit "$status"
