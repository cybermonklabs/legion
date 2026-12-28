#!/usr/bin/env bash
set -euo pipefail

base=bcba0cb075ff26b6df2b0906d8777c59999e84fa
patch=9154d2dc3c2bc7a74af3fd0e748f3df894e3c31ccb7e9b6fb6791894d7b98f53
RT_SOURCE_ROOT=$PWD
proof=/work/restore-combined
mkdir -p "$proof"
test "$(git rev-parse HEAD)" = "$base"
printf '%s  %s\n' "$patch" "$RT_INPUTS/combined.patch" | sha256sum -c -
git apply --cached "$RT_INPUTS/combined.patch"
tree=$(git write-tree)
test "$tree" = "88bb20ab86f85a564874fc13a2d3f755dd3450d0"
git diff --cached --name-only | LC_ALL=C sort > "$proof/paths.txt"
diff -u "$RT_INPUTS/paths.txt" "$proof/paths.txt"
sha256sum "$RT_INPUTS/"* > "$proof/inputs.txt"
git diff --cached --check -- . ":!patches/@milkdown%2Fpreset-commonmark@7.22.1.patch"
git diff --cached --name-only -z | git checkout-index -f -z --stdin
sha256sum -c "$RT_INPUTS/files.sha256" > "$proof/files.log"
printf '%s\t%s\t%s\n'  "$base" "$tree" "$patch" > "$proof/input.tsv"
printf '%s  %s\n' \
  cfadadc7eb943bda651c43325158848e2a576ec6f07e68061ebd6f641b675a58 packages/dispatch/e2e/links.e2e.ts \
  ee2580d7e5b2ba24fecc250e1426cad996f81494fb54c7db392df724457b497f packages/dispatch/e2e/comment-focus.e2e.ts \
  3fab0cbbae9d07eada2c3a09a3a7136ca2f8bad4556a5563acf8444c143bd3c1 packages/dispatch/e2e/tools/dispatch-browser-shard-suite.sh | tee "$proof/fixtures.sha256" | sha256sum -c -

bundle=$(mktemp -d "$TMPDIR/editor.XXXXXX")
mkdir -p "$bundle/bin"
pgbin=/usr/lib/postgresql/18/bin
"$pgbin/postgres" --version | tee "$proof/postgres.txt"
(command -v wget && wget --version | sed -n '1p') > "$proof/wget.txt"
curl --fail --silent --show-error --location --max-time 120 https://github.com/seaweedfs/seaweedfs/releases/download/3.97/linux_amd64.tar.gz --output "$bundle/weed.tgz"
printf '%s  %s\n' a5b73384efb1b3848e8ba464420475b2e0c12c17c32d7939546cd496728849a7 "$bundle/weed.tgz" | sha256sum -c -
tar -xOzf "$bundle/weed.tgz" weed > "$bundle/bin/weed"
chmod u+x "$bundle/bin/weed"
(
  cd packages/envoy
  GOMAXPROCS=6 go build -p 6 -tags testhooks -o "$bundle/bin/dispatch" ./cmd/dispatch
  GOMAXPROCS=6 go build -p 6 -o "$bundle/bin/connections" ./internal/dispatch/store/cmd/connections
  for target in cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer internal/cipher/ciphertest/requestseed:requestseed internal/testnats/cmd/natsd:natsd; do
    GOMAXPROCS=6 go build -p 6 -tags testhooks -o "$bundle/bin/${target#*:}" "./${target%%:*}"
  done
)
sha256sum "$bundle/bin/dispatch" "$bundle/bin/connections" "$bundle/bin/weed" > "$proof/native.sha256"
go version -m "$bundle/bin/dispatch" > "$proof/server-build-info.txt"
"$bundle/bin/connections" | tee "$proof/connections.txt"
/work/bin/rt-npm-cache bun install --frozen-lockfile
(cd packages/dispatch && bun ../contracts/scripts/gen-api.ts && bun run build:contracts)
(
  cd packages/dispatch
  cp web/src/features/shell/keymap.ts "$proof/keymap.final"
  cp "$RT_INPUTS/control.ts" web/src/features/shell/keymap.ts
  if bun run test:web web/src/features/shell/keymap.test.ts -t 'an editable chord leaves|a disabled chord has no effect' > "$proof/broken.log" 2>&1; then echo 'wrongly consumed prefixes not detected'; exit 1; fi
  grep -F '(fail) an editable chord leaves its prefix alone' "$proof/broken.log"
  grep -F '(fail) a disabled chord has no effect for its first press' "$proof/broken.log"
  grep -F '2 fail' "$proof/broken.log"
  cp "$proof/keymap.final" web/src/features/shell/keymap.ts
  git diff --quiet -- web/src/features/shell/keymap.ts
)
(cd packages/dispatch && bun run build:web:test --outDir "$bundle/web")
(cd "$bundle/web" && find . -type f -print0 | sort -z | xargs -0 sha256sum) > "$proof/web.sha256"
test -s "$proof/web.sha256"
sha256sum "$proof/web.sha256" > "$proof/web-manifest.txt"

cd packages/dispatch
bunx --no-install biome check web/src/features/shell/keymap.ts web/src/features/shell/keymap.test.ts
bun run test:web web/src/features/shell/keymap.test.ts 2>&1 | tee "$proof/units.log"
printf 'target\telapsed_seconds\texit\n' > "$proof/served-caps.tsv"
any_failed=0
for ((number=2195; number<=2207; number++)); do
  if [[ "$number" = 2195 ]]; then
    spec=e2e/comment-focus.e2e.ts
    split=1/1
  else
    spec=e2e/links.e2e.ts
    split="$((number - 2195))/12"
  fi
  target="$proof/e2e_full_shard_$number"
  temporary=$(mktemp -d "$TMPDIR/t.XXXXXX")
  mkdir -p "$target/test.outputs" "$temporary/test"
  start=$(date +%s%N)
  status=0
  env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL CI='' PATH="$bundle/bin:$PATH" \
    TEST_SRCDIR="$bundle" PGBIN="$pgbin" TMPDIR="$temporary" RUNNER_TEMP="$temporary" \
    TEST_TMPDIR="$temporary/test" TEST_UNDECLARED_OUTPUTS_DIR="$target/test.outputs" \
    XML_OUTPUT_FILE="$target/test.xml" TEST_TARGET="//packages/dispatch:e2e_full_shard_$number" \
    TEST_TIMEOUT=60 DISPATCH_E2E_CPU_BUDGET=4 \
    timeout --signal=TERM --kill-after=15s 60s bash e2e/run-browser-shard.sh \
    e2e/tools/dispatch-browser-built-inputs.sh --web-dist web --binaries bin -- \
    e2e/tools/dispatch-browser-shard-suite.sh --target "$number" real --split "$split" -- "$spec" \
    2>&1 | tee "$target/test.log" || status=$?
  end=$(date +%s%N)
  python3 -c 'import sys; n,a,b,s=sys.argv[1:]; print(f"{n}\t{(int(b)-int(a))/1e9:.3f}\t{s}")' "$number" "$start" "$end" "$status" | tee -a "$proof/served-caps.tsv"
  if [[ "$status" -ne 0 ]]; then any_failed=1; fi
done
awk -F '\t' 'NR > 1 && ($2 <= 0 || $2 >= 60 || $3 != 0) { bad=1 } END { exit (bad || NR != 14) }' "$proof/served-caps.tsv"
test "$any_failed" = 0

work=$bundle
cp "$RT_INPUTS/remaining-links.e2e.ts" e2e/
fail=0
run_case() {
  local name=$1 project=$2 rows=$3 file=$4 pattern=$5
  env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
    DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$work/bin/dispatch" \
    DISPATCH_E2E_ISSUER_BIN="$work/bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$work/bin" \
    DISPATCH_E2E_WEB_DIST="$work/web" TEST_UNDECLARED_OUTPUTS_DIR="$proof" DISPATCH_E2E_PROCESSES=1 \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$proof/$name.json" bunx --no-install playwright test --config e2e/playwright.config.ts \
    --project="$project" --workers=1 --retries=0 --reporter=line,json --trace=retain-on-failure --output "$proof/$name-traces" -g "$pattern" "e2e/$file.e2e.ts" \
    2>&1 | tee "$proof/$name.log" || fail=1
  jq -e --argjson n "$rows" '.stats | .expected == $n and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$proof/$name.json" || fail=1
}
run_case messages-chrome chromium 3 remaining-links 'pointer navigation in'
run_case messages-firefox firefox 3 remaining-links 'pointer navigation in'

env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS \
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$work/bin/dispatch" \
  DISPATCH_E2E_ISSUER_BIN="$work/bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$work/bin" \
  DISPATCH_E2E_WEB_DIST="$work/web" TEST_UNDECLARED_OUTPUTS_DIR="$proof" DISPATCH_E2E_PROCESSES=1 \
  PLAYWRIGHT_JSON_OUTPUT_FILE="$proof/whole-address.json" bunx --no-install playwright test --config e2e/playwright.config.ts \
  --project=chromium --workers=1 --retries=0 --reporter=line,json --trace=retain-on-failure --output "$proof/whole-address-traces" \
  e2e/editor-marks-and-redo.e2e.ts e2e/email-links.e2e.ts e2e/paste-stores-what-was-pasted.e2e.ts \
  2>&1 | tee "$proof/whole-address.log" || fail=1
jq -e '.stats | .expected == 16 and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$proof/whole-address.json" || fail=1
cd "$RT_SOURCE_ROOT"
go -C packages/envoy test -count=1 -v -run '^Test(AnEditOfATextMainStores.*|.*Footnote.*|AcceptSuggestionReplacesMarkedTextAndRemovesTheMark|AnAcceptedSuggestionOverPartOfALinkWrittenAsItsOwnTextIsRefused|EveryWriteThatCarriesTheWritersTextTakesTheFallback)$' \
  ./internal/dispatch/docs ./internal/dispatch/api 2>&1 | tee "$proof/writer.log" || fail=1
grep -q -- '--- PASS:' "$proof/writer.log" || fail=1
probe=packages/envoy/internal/dispatch/pmdoc/restore_edits_probe_test.go
test ! -e "$probe"
cp "$RT_INPUTS/forward-reference.go" "$probe"
if RESTORE_DROP_BASE_LABELS=1 go -C packages/envoy test -count=1 -v -run '^TestRestoreEditsForwardReferenceBesideAddress$' ./internal/dispatch/pmdoc > "$proof/footnote-control.log" 2>&1; then
  fail=1
fi
grep -q 'FAIL: TestRestoreEditsForwardReferenceBesideAddress/base_fragment' "$proof/footnote-control.log" || fail=1
grep -q 'FAIL: TestRestoreEditsForwardReferenceBesideAddress/base_inline' "$proof/footnote-control.log" || fail=1
grep -q 'PASS: TestRestoreEditsForwardReferenceBesideAddress/written_fragment' "$proof/footnote-control.log" || fail=1
grep -q 'PASS: TestRestoreEditsForwardReferenceBesideAddress/written_inline' "$proof/footnote-control.log" || fail=1
env -u RESTORE_DROP_BASE_LABELS go -C packages/envoy test -count=1 -v -run '^TestRestoreEditsForwardReferenceBesideAddress$' ./internal/dispatch/pmdoc 2>&1 | tee "$proof/footnote.log" || fail=1
grep -q 'PASS: TestRestoreEditsForwardReferenceBesideAddress/base_fragment' "$proof/footnote.log" || fail=1
grep -q 'PASS: TestRestoreEditsForwardReferenceBesideAddress/base_inline' "$proof/footnote.log" || fail=1
rm -- "$probe"
exit "$fail"
