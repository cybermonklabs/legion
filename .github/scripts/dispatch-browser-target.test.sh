#!/usr/bin/env bash
# Tests for .github/scripts/dispatch-browser-target.sh, what every Dispatch browser target runs
# before its leg, and for the reporters .github/scripts/dispatch-browser-shard-suite.sh runs.
#
# Each case copies the script under test into a miniature checkout under a temporary directory,
# with stand-in binaries, a stand-in dashboard and a stand-in bun and weed first on PATH, and
# runs it as a target runs it under bazel test, with TEST_TMPDIR and TEST_UNDECLARED_OUTPUTS_DIR
# set. The shard suite's case holds the json reporter to its place in the reporter list and the
# JSON report to the file Bazel keeps as test.outputs/playwright-report.json: the stand-in bun,
# given `x playwright`, writes the report where PLAYWRIGHT_JSON_OUTPUT_FILE names it only when
# `json` is a reporter it was given, as Playwright does.
#
# Run from anywhere: .github/scripts/dispatch-browser-target.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

source "$script_dir/test-lib.sh"

# checkout <name>: a miniature checkout with the two scripts under test, the stand-ins on its own
# PATH directory, six stand-in binaries and a dashboard; prints its root.
checkout() {
  local root="$work/$1"
  mkdir -p "$root/.github/scripts" "$root/packages/dispatch/e2e" "$root/packages/envoy/internal/tests3" \
    "$root/packages/contracts/src" "$root/bin" "$root/bazel-out/e2e-bin" "$root/bazel-out/dashboard/web" \
    "$root/test/tmp" "$root/test/outputs"
  cp "$script_dir/dispatch-browser-target.sh" "$script_dir/dispatch-browser-shard-suite.sh" "$root/.github/scripts/"
  for binary in broker dev-oidc-issuer dispatch natsd requestseed; do
    printf '#!/bin/sh\necho %s\n' "$binary" > "$root/bazel-out/e2e-bin/$binary"
  done
  printf '#!/bin/sh\necho 1012\n' > "$root/bazel-out/e2e-bin/connections"
  chmod +x "$root"/bazel-out/e2e-bin/*
  echo '<!doctype html>' > "$root/bazel-out/dashboard/web/index.html"
  echo '{"name": "@legion/contracts"}' > "$root/packages/contracts/package.json"
  echo 'export const a = 1;' > "$root/packages/contracts/src/a.ts"
  mkdir -p "$root/packages/contracts/schemas/dispatch-openapi" \
    "$root/packages/contracts/schemas/dispatch-openapi-v2" "$root/packages/contracts/scripts"
  echo '{}' > "$root/packages/contracts/schemas/dispatch-openapi/metadata.json"
  echo '{}' > "$root/packages/contracts/schemas/dispatch-openapi-v2/metadata.json"
  echo '// generator' > "$root/packages/contracts/scripts/gen-api.ts"
  echo '// entry reader' > "$root/packages/contracts/scripts/openapi-files.ts"
  # bun: records each call, and `bun run build:dispatch` writes the contracts' dist.
  cat > "$root/bin/bun" <<'SH'
#!/usr/bin/env bash
echo "$PWD $*" >> "$STAND_IN_CALLS"
if [ "$*" = "packages/contracts/scripts/gen-api.ts" ]; then
  [ "${STAND_IN_GEN_API_STATUS:-0}" = 0 ] || exit "$STAND_IN_GEN_API_STATUS"
  echo '{}' > packages/contracts/schemas/dispatch-openapi.json
  echo '{}' > packages/contracts/schemas/dispatch-openapi-v2.json
fi
if [ "$*" = "run build:dispatch" ]; then mkdir -p dist && echo built > dist/index.js; fi
SH
  chmod +x "$root/bin/bun"
  echo "$root"
}

# leg <root>: a command that records what the leg reads and writes the JSON report where it is told.
leg() {
  cat > "$1/leg.sh" <<'SH'
#!/usr/bin/env bash
{
  echo "json=$PLAYWRIGHT_JSON_OUTPUT_FILE"
  echo "server=$DISPATCH_E2E_SERVER_BIN"
  echo "issuer=$DISPATCH_E2E_ISSUER_BIN"
  echo "broker=$DISPATCH_E2E_BROKER_BIN_DIR"
  echo "home=$HOME"
  echo "tmpdir=$TMPDIR"
  echo "pwd=$PWD"
} > "$TEST_UNDECLARED_OUTPUTS_DIR/leg-env.txt"
echo '{"suites": []}' > "$PLAYWRIGHT_JSON_OUTPUT_FILE"
SH
  chmod +x "$1/leg.sh"
}

# run_target <root> [<argument>...]: the wrapper from packages/dispatch, as a target runs it.
run_target() {
  local root=$1
  shift
  set +e
  out=$(cd "$root/packages/dispatch" &&
    PATH="$root/bin:$PATH" STAND_IN_CALLS="$root/calls.txt" \
      TEST_TMPDIR="$root/test/tmp" TEST_UNDECLARED_OUTPUTS_DIR="$root/test/outputs" \
      "$root/.github/scripts/dispatch-browser-target.sh" "$@" 2>&1)
  status=$?
  set -e
}

echo "case: a leg on the runner places the binaries, the dashboard and the contracts' dist, and names its JSON report"
root=$(checkout places)
leg "$root"
DISPATCH_E2E_PG_CONNECTIONS=1012 run_target "$root" "$root/bazel-out/e2e-bin/dispatch" "$root/bazel-out/dashboard" -- "$root/leg.sh"
check "exits 0" "$(is "$status" 0)"
outputs="$root/test/outputs"
check "names the JSON report at the top of the test's undeclared outputs" \
  "$(contains "$(cat "$outputs/leg-env.txt")" "^json=$outputs/playwright-report.json$")"
check "and the leg wrote it there" "$(is "$(cat "$outputs/playwright-report.json" 2>/dev/null)" '{"suites": []}')"
broker_dir="$root/packages/envoy/out/dispatch-e2e-broker"
check "places each binary run-broker.sh serves, executable" \
  "$(is "$(for b in broker dev-oidc-issuer dispatch natsd requestseed; do [ -x "$broker_dir/$b" ] && cmp -s "$broker_dir/$b" "$root/bazel-out/e2e-bin/$b" && echo "$b"; done | wc -l)" 5)"
check "exports the server, the issuer and the broker's directory from there" \
  "$(contains "$(cat "$outputs/leg-env.txt")" "^server=$broker_dir/dispatch$")"
check "places the dashboard in web/dist" "$(is "$(cat "$root/packages/dispatch/web/dist/index.html")" '<!doctype html>')"
check "builds the contracts' dist once" "$(is "$(grep -c 'run build:dispatch' "$root/calls.txt")" 1)"
check "assembles the documents from the root before building contracts" \
  "$(is "$(cat "$root/calls.txt")" "$root packages/contracts/scripts/gen-api.ts"$'\n'"$root/packages/contracts run build:dispatch")"
check "gives the leg a HOME of the test's own" \
  "$(contains "$(cat "$outputs/leg-env.txt")" "^home=$root/test/tmp/home$")"
leg_tmp=$(sed -n 's/^tmpdir=//p' "$outputs/leg-env.txt")
check "and a TMPDIR of its own under /tmp, short enough for a unix socket under it" \
  "$(contains "$leg_tmp" '^/tmp/dispatch-e2e\.[A-Za-z0-9]\{6\}$')"
check "which it removes when the leg ends" "$(is "$([ -e "$leg_tmp" ] && echo left || echo removed)" removed)"
check "runs the leg from packages/dispatch" "$(contains "$(cat "$outputs/leg-env.txt")" "^pwd=$root/packages/dispatch$")"

echo "case: a second leg on the same sources builds the contracts' dist no second time"
run_target "$root" "$root/bazel-out/e2e-bin/dispatch" "$root/bazel-out/dashboard" -- "$root/leg.sh"
check "exits 0" "$(is "$status" 0)"
check "the dist is built once" "$(is "$(grep -c 'run build:dispatch' "$root/calls.txt")" 1)"
check "the OpenAPI documents are assembled once" "$(is "$(grep -c 'packages/contracts/scripts/gen-api.ts' "$root/calls.txt")" 1)"
echo 'export const b = 2;' > "$root/packages/contracts/src/b.ts"
run_target "$root" "$root/bazel-out/e2e-bin/dispatch" "$root/bazel-out/dashboard" -- "$root/leg.sh"
check "a changed source builds it again" "$(is "$(grep -c 'run build:dispatch' "$root/calls.txt")" 2)"

echo "case: each OpenAPI input invalidates the assembled documents"
generations=1
for input in schemas/dispatch-openapi/metadata.json schemas/dispatch-openapi-v2/metadata.json scripts/gen-api.ts scripts/openapi-files.ts; do
  printf '\n' >> "$root/packages/contracts/$input"
  run_target "$root" "$root/bazel-out/e2e-bin/dispatch" "$root/bazel-out/dashboard" -- "$root/leg.sh"
  generations=$((generations + 1))
  check "$input: exits 0" "$(is "$status" 0)"
  check "$input: assembles again" "$(is "$(grep -c 'packages/contracts/scripts/gen-api.ts' "$root/calls.txt")" "$generations")"
done

echo "case: either missing output is assembled again with unchanged inputs"
for document in dispatch-openapi.json dispatch-openapi-v2.json; do
  rm "$root/packages/contracts/schemas/$document"
  run_target "$root" "$root/bazel-out/e2e-bin/dispatch" "$root/bazel-out/dashboard" -- "$root/leg.sh"
  generations=$((generations + 1))
  check "$document: exits 0" "$(is "$status" 0)"
  check "$document: assembles again" "$(is "$(grep -c 'packages/contracts/scripts/gen-api.ts' "$root/calls.txt")" "$generations")"
done

echo "case: failed OpenAPI assembly stops the leg"
rm "$root/packages/contracts/schemas/dispatch-openapi.json" "$root/test/outputs/leg-env.txt"
STAND_IN_GEN_API_STATUS=9 run_target "$root" "$root/bazel-out/e2e-bin/dispatch" "$root/bazel-out/dashboard" -- "$root/leg.sh"
check "preserves the generator's failure" "$(is "$status" 9)"
check "runs no leg" "$(is "$([ -e "$root/test/outputs/leg-env.txt" ] && echo ran || echo none)" none)"

echo "case: a connection limit other than the store's count"
root=$(checkout connections)
leg "$root"
DISPATCH_E2E_PG_CONNECTIONS=1000 run_target "$root" "$root/bazel-out/e2e-bin/dispatch" "$root/bazel-out/dashboard" -- "$root/leg.sh"
check "fails" "$(is "$status" 1)"
check "names the count to write in the configuration" "$(contains "$out" "write --test_env=DISPATCH_E2E_PG_CONNECTIONS=1012")"
check "and runs no leg" "$(is "$([ -e "$root/test/outputs/leg-env.txt" ] && echo ran || echo none)" none)"

echo "case: binaries without the broker"
root=$(checkout no-broker)
leg "$root"
rm "$root/bazel-out/e2e-bin/broker"
run_target "$root" "$root/bazel-out/e2e-bin/dispatch" "$root/bazel-out/dashboard" -- "$root/leg.sh"
check "fails" "$(is "$status" 2)"
check "names the binary" "$(contains "$out" "holds no executable broker")"

echo "case: no command after the two directories"
run_target "$root" "$root/bazel-out/e2e-bin/dispatch" "$root/bazel-out/dashboard"
check "fails" "$(is "$status" 2)"
check "says what it takes" "$(contains "$out" "takes the binaries, the dashboard and the leg's command")"

echo "case: the shard leg runs the json reporter into the file Bazel keeps"
root=$(checkout shard)
outputs="$root/test/outputs"
# The leg's own neighbours, each a stand-in: the store's wait and check, the sampler and the record.
printf '#!/bin/sh\nexit 0\n' > "$root/.github/scripts/dispatch-browser-wait-for-store.sh"
printf '#!/bin/sh\n[ "$1" != sample ] || exec sleep 300\n' > "$root/.github/scripts/dispatch-browser-samples.sh"
printf '#!/bin/sh\nmkdir -p "$RUNNER_TEMP/dispatch-e2e-record"\n' > "$root/.github/scripts/dispatch-browser-shard-record.sh"
printf '#!/bin/sh\nexit 0\n' > "$root/packages/envoy/internal/tests3/one-collection.sh"
printf '#!/bin/sh\nexec sleep 300\n' > "$root/bin/weed"
cat > "$root/bin/bun" <<'SH'
#!/usr/bin/env bash
[ "$1 $2" = "x playwright" ] || { echo "stand-in bun: not bun x playwright: $*" >&2; exit 2; }
shift 2
printf '%s\n' "$@" > "$STAND_IN_ARGS"
echo "blob=$PLAYWRIGHT_BLOB_OUTPUT_DIR/$PLAYWRIGHT_BLOB_OUTPUT_NAME" >> "$STAND_IN_ARGS"
for argument in "$@"; do
  case $argument in
    --reporter=*) [[ ,${argument#--reporter=}, == *,json,* ]] && echo '{"suites": []}' > "$PLAYWRIGHT_JSON_OUTPUT_FILE" ;;
  esac
done
echo "Running 3 tests using 4 workers, shard 1 of 6"
SH
chmod +x "$root"/.github/scripts/*.sh "$root/packages/envoy/internal/tests3/one-collection.sh" "$root/bin/weed" "$root/bin/bun"
set +e
out=$(cd "$root/packages/dispatch" &&
  PATH="$root/bin:$PATH" STAND_IN_ARGS="$root/args.txt" \
    TEST_TMPDIR="$root/test/tmp" TEST_UNDECLARED_OUTPUTS_DIR="$outputs" \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$outputs/playwright-report.json" \
    "$root/.github/scripts/dispatch-browser-shard-suite.sh" 1 full 1012 6 2>&1)
status=$?
set -e
check "exits 0" "$(is "$status" 0)"
check "names json among the reporters, beside list and blob" \
  "$(contains "$(cat "$root/args.txt")" '^--reporter=list,blob,json,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts$')"
check "writes the JSON report at the top of the test's undeclared outputs" \
  "$(is "$(cat "$outputs/playwright-report.json" 2>/dev/null)" '{"suites": []}')"
check "writes its blob report there too, named for the leg" \
  "$(contains "$(cat "$root/args.txt")" "^blob=$outputs/blob-report/report-shard-1.zip$")"
check "keeps the traces of failed rows there" "$(contains "$(cat "$root/args.txt")" "^$outputs/test-results$")"
check "writes the row count it printed" "$(is "$(cat "$outputs/rows/shard-1.txt")" 3)"
check "keeps its record" "$(is "$([ -d "$outputs/record" ] && echo kept)" kept)"

summary "dispatch-browser-target.sh and the shard suite's reporters"
