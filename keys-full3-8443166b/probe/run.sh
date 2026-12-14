#!/usr/bin/env bash
set -euo pipefail

if [[ ( $# != 2 && $# != 3 ) || ( ${2-} != candidate && ${2-} != old-rule ) || ( $# == 3 && -z ${3-} ) ]]; then
  printf 'usage: bash keys/run.sh <remote-disposable-checkout> candidate|old-rule [playwright-grep]\n' >&2
  exit 64
fi
repo=$(realpath "$1")
mode=$2
bundle=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
: "${TMPDIR:?The remote runner must provide TMPDIR for installs and scratch}"
: "${CC:?Prepare CI LLVM and set CC to its clang}"
: "${CXX:?Prepare CI LLVM and set CXX to its clang++}"
if [[ -n ${PLAYWRIGHT_BASE_URL:-} || -n ${DISPATCH_E2E_REUSE_SERVERS:-} || -n ${DISPATCH_E2E_SERVER_BIN:-} ]]; then
  printf 'The key probe requires its own rebuilt disposable real-stack harness, not deployed or reused servers.\n' >&2
  exit 64
fi
work=$(mktemp -d "$TMPDIR/l3830-keys.XXXXXX")
out="$repo/out/l3830-keys/$mode"
grep_args=()
if [[ $# == 3 ]]; then
  grep_args=(--grep "$3")
  out="$out/filtered"
fi
mkdir -p "$out" "$work/oracle"
trap 'rm -rf -- "$work"' EXIT

for file in after-code-inputs.ts after-code-semantics.ts after-code-surfaces.ts after-code-ask-readers.ts after-code-keys.e2e.ts commonmark-oracle.cjs; do
  cp -- "$bundle/$file" "$repo/packages/dispatch/e2e/$file"
done

export BUN_INSTALL_CACHE_DIR="$work/bun-cache"
export npm_config_cache="$work/npm-cache"
export PLAYWRIGHT_HTML_OPEN=never
export CGO_ENABLED=1
export CGO_CXXFLAGS="${CGO_CXXFLAGS:--O2 -g -nostdinc++}"
export CGO_LDFLAGS="${CGO_LDFLAGS:--O2 -g -fuse-ld=lld -nostdlib++}"
export L3830_COMMONMARK_ROOT="$work/oracle/node_modules/commonmark"
export DISPATCH_E2E_PG_BIN="${DISPATCH_E2E_PG_BIN:-/usr/lib/postgresql/18/bin}"
unset DATABASE_URL OMP_SESSION_SQL_DSN_FILE PLAYWRIGHT_BASE_URL DISPATCH_E2E_REUSE_SERVERS DISPATCH_E2E_SERVER_WEB_DIST

npm install --prefix "$work/oracle" --ignore-scripts --no-audit --no-fund commonmark@0.31.2
node "$bundle/record-build.cjs" oracle "$work/oracle/package-lock.json" > "$out/oracle-pin.json"
(cd "$repo" && bun install --frozen-lockfile --backend=copyfile)
if [[ $mode == old-rule ]]; then
  node "$bundle/restore-old-rule.cjs" "$repo" > "$out/old-rule-mutation.json"
fi
(cd "$repo/packages/dispatch" && bun run build:contracts)
(cd "$repo/packages/proof-editor" && bun run build:engine)
(cd "$repo/packages/dispatch" && bun run build:web)
node "$bundle/record-build.cjs" build "$repo" > "$out/build-inputs.json"

export PLAYWRIGHT_JSON_OUTPUT_NAME="$out/playwright-report.json"
(cd "$repo/packages/dispatch" && bunx playwright test --config e2e/playwright.config.ts \
  --project=chromium --workers=1 --retries=0 \
  --output "$out/test-results" \
  --reporter=line,json,./e2e/failure-reporter.ts \
  e2e/after-code-keys.e2e.ts "${grep_args[@]}")
