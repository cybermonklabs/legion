#!/usr/bin/env bash
set -euo pipefail
root=${DRAFT_ROOT:?}
inputs=${DRAFT_INPUTS:?}
commit_a=9e1d917052ae092ffe0f02497e186b88c1ea3d9e
commit_b=1752b515d8dd78c7e6d733ecf8a71272f9fa4439
candidate_commit=9e1d917052ae092ffe0f02497e186b88c1ea3d9e
[[ "$root" == /work/* && "$inputs" == /work/* && "$TMPDIR" == /work/* ]]
[[ $(git -C "$root" rev-parse HEAD) == "$commit_a" ]]
[[ -z $(git -C "$root" status --porcelain) ]]
[[ -z ${PLAYWRIGHT_BASE_URL:-} && -z ${DISPATCH_E2E_REUSE_SERVERS:-} ]]
work=$(mktemp -d "$TMPDIR/draft-legacy.XXXXXXXX")
evidence=/work/draft-legacy-evidence
mkdir -p "$work/bin" "$evidence"
{
  printf 'candidate_base=%s\npredecessor=%s\n' "$commit_a" "$commit_b"
  git -C "$root" rev-parse "$commit_a^{tree}"
  git -C /work/second rev-parse "$commit_b^{tree}"
  sha256sum "$inputs/"*
} | tee "$evidence/inputs.txt"

git -C /work/second archive --format=tar.gz --output="$work/v51.8.5.tar.gz" "$commit_b"
archived_commit=$(python3 -c 'import sys, tarfile; print(tarfile.open(sys.argv[1]).pax_headers["comment"])' "$work/v51.8.5.tar.gz")
[[ "$archived_commit" == "$commit_b" ]]
sha256sum "$work/v51.8.5.tar.gz" | tee -a "$evidence/inputs.txt"
/work/bin/rt-npm-cache bash "$root/packages/envoy/scripts/build-dispatch-build.sh" --commit "$commit_b" --archive "$work/v51.8.5.tar.gz" --out "$work/b"
[[ $(<"$work/b/COMMIT") == "$commit_b" ]]

[[ $(git -C "$root" write-tree) == "$(git -C "$root" rev-parse "HEAD^{tree}")" ]]
printf 'candidate_commit=%s\ncandidate_tree=%s\n' "$candidate_commit" "$(git -C "$root" write-tree)" | tee -a "$evidence/inputs.txt"
go -C "$root/packages/envoy" run ./cmd/dispatch openapi
cd "$root"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
(cd "$root/packages/contracts" && bun run build:dispatch)
(cd "$root/packages/dispatch" && DISPATCH_BUILD="$candidate_commit" bun run build:web)
dist=$root/packages/dispatch/web/dist
for target in cmd/dispatch:dispatch cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer \
  internal/cipher/ciphertest/requestseed:requestseed internal/testnats/cmd/natsd:natsd; do
  go -C "$root/packages/envoy" build -tags testhooks -ldflags "-X main.buildCommit=$candidate_commit" -o "$work/bin/${target#*:}" "./${target%%:*}"
done
{
  node --version
  bun --version
  go version
  sha256sum "$dist/index.html" "$work/b/web/index.html" "$work/bin/dispatch" "$work/b/envoy-dispatch" "$work/b/dispatch.js"
} | tee -a "$evidence/inputs.txt"
(cd "$dist" && find . -type f -print0 | sort -z | xargs -0 -r sha256sum) > "$evidence/asset-manifest-a.sha256"
(cd "$work/b/web" && find . -type f -print0 | sort -z | xargs -0 -r sha256sum) > "$evidence/asset-manifest-b.sha256"
sha256sum "$evidence/asset-manifest-a.sha256" "$evidence/asset-manifest-b.sha256" | tee -a "$evidence/inputs.txt"

dispatch=$root/packages/dispatch
cp "$inputs/draft-legacy.multiprocess.e2e.ts" "$dispatch/e2e/draft-legacy.multiprocess.e2e.ts"
cp "$inputs/extend-keyed-fixture.py" "$evidence/extend-keyed-fixture.py"
sha256sum "$dispatch/e2e/keyed-writes.e2e.ts" "$dispatch/e2e/cross-build.multiprocess.e2e.ts" | tee -a "$evidence/inputs.txt"
python3 "$inputs/extend-keyed-fixture.py" "$dispatch/e2e/keyed-writes.e2e.ts" "$dispatch/e2e/legacy-proof-keyed-writes.e2e.ts"
sha256sum "$dispatch/e2e/legacy-proof-keyed-writes.e2e.ts" | tee -a "$evidence/inputs.txt"
[[ -x /usr/lib/postgresql/18/bin/initdb && -x "$work/b/envoy-dispatch" && -x "$work/bin/dispatch" ]]
cd "$dispatch"
common=(env -u DATABASE_URL -u DISPATCH_TEST_DATABASE_URL -u PLAYWRIGHT_BASE_URL -u DISPATCH_E2E_REUSE_SERVERS
  DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN="$work/bin/dispatch"
  DISPATCH_E2E_ISSUER_BIN="$work/bin/dev-oidc-issuer" DISPATCH_E2E_BROKER_BIN_DIR="$work/bin"
  DISPATCH_E2E_WEB_DIST="$dist" TEST_UNDECLARED_OUTPUTS_DIR="$evidence")
multiprocess=(DISPATCH_E2E_BINARY_B="$work/b/envoy-dispatch" DISPATCH_E2E_WEB_DIST_B="$work/b/web")
reporter=(--project=chromium --workers=1 --retries=0 --reporter=line,json --trace=retain-on-failure)
any_failure=0
run() {
  local label=$1 expected=$2
  shift 2
  local -a statuses
  local result
  set +e
  "$@" 2>&1 | tee "$evidence/$label.log"
  statuses=("${PIPESTATUS[@]}")
  set -e
  result=${statuses[0]}
  printf '%s browser_exit=%s expected_rows=%s\n' "$label" "$result" "$expected" | tee -a "$evidence/inputs.txt"
  if [[ $result != 0 || ${statuses[1]} != 0 ]]; then any_failure=1; fi
  if [[ -f "$evidence/$label.json" ]]; then
    jq -c '.stats' "$evidence/$label.json"
    if ! jq -e --argjson rows "$expected" '.stats | .expected == $rows and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$evidence/$label.json" >/dev/null; then any_failure=1; fi
  else
    printf '%s did not reach Playwright JSON reporting\n' "$label"
    any_failure=1
  fi
}

run negative-control 2 "${common[@]}" "${multiprocess[@]}" DRAFT_LEGACY_CONTROL=1 PLAYWRIGHT_JSON_OUTPUT_FILE="$evidence/negative-control.json" \
  bun run e2e:multiprocess:run -- "${reporter[@]}" --output "$evidence/control-traces" \
  --grep 'legacy draft: v51.8.5 writes' e2e/draft-legacy.multiprocess.e2e.ts
run two-builds 7 "${common[@]}" "${multiprocess[@]}" PLAYWRIGHT_JSON_OUTPUT_FILE="$evidence/two-builds.json" \
  bun run e2e:multiprocess:run -- "${reporter[@]}" --output "$evidence/two-build-traces" \
  --grep 'legacy draft:|a kept write a page of [AB] kept while Dispatch was unreachable lands once' \
  e2e/draft-legacy.multiprocess.e2e.ts e2e/cross-build.multiprocess.e2e.ts
run keyed-writes 3 "${common[@]}" DISPATCH_E2E_PROCESSES=1 PLAYWRIGHT_JSON_OUTPUT_FILE="$evidence/keyed-writes.json" \
  bunx --no-install playwright test --config "$dispatch/e2e/playwright.config.ts" "${reporter[@]}" --output "$evidence/keyed-traces" \
  --grep 'a write whose key has expired stops and offers a new write|an answer whose request reached Dispatch before a reload|a sign-out confirmed with a write queued behind a held one' \
  e2e/legacy-proof-keyed-writes.e2e.ts
exit "$any_failure"
