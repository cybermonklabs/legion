#!/usr/bin/env bash
# Tests for .github/scripts/dispatch-browser-target.sh, what every Dispatch browser target runs
# before its leg, for the reporters .github/scripts/dispatch-browser-shard-suite.sh runs, and for
# the own check that suite and .github/scripts/dispatch-browser-alone-suite.sh run at their end.
#
# Each case copies the script under test into a miniature checkout under a temporary directory,
# with stand-in binaries, a stand-in dashboard and a stand-in bun, bunx and weed first on PATH, and
# runs it as a target runs it under bazel test, with TEST_TMPDIR and TEST_UNDECLARED_OUTPUTS_DIR
# set. The shard suite's case holds the json reporter to its place in the reporter list and the
# JSON report to the file Bazel keeps as test.outputs/playwright-report.json: the stand-in bunx
# writes the report where PLAYWRIGHT_JSON_OUTPUT_FILE names it only when `json` is a reporter it
# was given, as Playwright does.
#
# The suites' cases run the real .github/scripts/dispatch-browser-own-check.sh over what the
# stand-in run wrote: a blob report whose text is its row count, and a shard leg's two row lists.
# The stand-in's merge-reports writes the rows of the blob it is given as a JSON report's stats,
# to PLAYWRIGHT_JSON_OUTPUT_FILE where that is set, else to PLAYWRIGHT_JSON_OUTPUT_NAME, as
# Playwright's json reporter does, so a check that let the target's PLAYWRIGHT_JSON_OUTPUT_FILE
# through would write over the leg's playwright-report.json. The own check over real blob reports
# is .github/scripts/dispatch-browser-own-check.test.sh's.
#
# Run from anywhere: .github/scripts/dispatch-browser-target.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

source "$script_dir/test-lib.sh"

# checkout <name>: a miniature checkout with the scripts under test, the stand-ins on its own
# PATH directory, six stand-in binaries and a dashboard; prints its root.
checkout() {
  local root="$work/$1"
  mkdir -p "$root/.github/scripts" "$root/packages/dispatch/e2e" "$root/packages/envoy/internal/tests3" \
    "$root/packages/contracts/src" "$root/bin" "$root/bazel-out/e2e-bin" "$root/bazel-out/dashboard/web" \
    "$root/test/tmp" "$root/test/outputs"
  cp "$script_dir/dispatch-browser-target.sh" "$script_dir/dispatch-browser-shard-suite.sh" \
    "$script_dir/dispatch-browser-alone-suite.sh" "$script_dir/dispatch-browser-own-check.sh" \
    "$root/.github/scripts/"
  for binary in broker dev-oidc-issuer dispatch natsd requestseed; do
    printf '#!/bin/sh\necho %s\n' "$binary" > "$root/bazel-out/e2e-bin/$binary"
  done
  printf '#!/bin/sh\necho 1012\n' > "$root/bazel-out/e2e-bin/connections"
  chmod +x "$root"/bazel-out/e2e-bin/*
  echo '<!doctype html>' > "$root/bazel-out/dashboard/web/index.html"
  echo '{"name": "@legion/contracts"}' > "$root/packages/contracts/package.json"
  echo 'export const a = 1;' > "$root/packages/contracts/src/a.ts"
  # bun: records each call, and `bun run build:dispatch` writes the contracts' dist.
  cat > "$root/bin/bun" <<'SH'
#!/usr/bin/env bash
echo "$PWD $*" >> "$STAND_IN_CALLS"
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
check "gives the leg a HOME and a TMPDIR of the test's own" \
  "$(contains "$(cat "$outputs/leg-env.txt")" "^home=$root/test/tmp/home$")"
check "runs the leg from packages/dispatch" "$(contains "$(cat "$outputs/leg-env.txt")" "^pwd=$root/packages/dispatch$")"

echo "case: a second leg on the same sources builds the contracts' dist no second time"
run_target "$root" "$root/bazel-out/e2e-bin/dispatch" "$root/bazel-out/dashboard" -- "$root/leg.sh"
check "exits 0" "$(is "$status" 0)"
check "the dist is built once" "$(is "$(grep -c 'run build:dispatch' "$root/calls.txt")" 1)"
echo 'export const b = 2;' > "$root/packages/contracts/src/b.ts"
run_target "$root" "$root/bazel-out/e2e-bin/dispatch" "$root/bazel-out/dashboard" -- "$root/leg.sh"
check "a changed source builds it again" "$(is "$(grep -c 'run build:dispatch' "$root/calls.txt")" 2)"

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

# leg_stand_ins <root>: the legs' own neighbours in that checkout, each a stand-in (the store's
# wait and check, the sampler, the two records and weed), and a bunx that stands in for Playwright.
# Its test run records its arguments in STAND_IN_ARGS, writes the JSON report where
# PLAYWRIGHT_JSON_OUTPUT_FILE names it when json is a reporter it was given, writes a blob report
# whose text is its three rows (none where STAND_IN_BLOB is `none`) and, for a sharded run, the
# shard reporter's two lists where DISPATCH_E2E_LEG_ROWS_DIR names a directory, prints the list
# reporter's count line and exits STAND_IN_STATUS (0 where unset). Its merge-reports writes the
# rows of the blob report it is given as a JSON report's stats, where the json reporter would.
leg_stand_ins() {
  local root=$1
  printf '#!/bin/sh\nexit 0\n' > "$root/.github/scripts/dispatch-browser-wait-for-store.sh"
  printf '#!/bin/sh\n[ "$1" != sample ] || exec sleep 300\n' > "$root/.github/scripts/dispatch-browser-samples.sh"
  printf '#!/bin/sh\nmkdir -p "$RUNNER_TEMP/dispatch-e2e-record"\n' > "$root/.github/scripts/dispatch-browser-shard-record.sh"
  printf '#!/bin/sh\nmkdir -p "$RUNNER_TEMP/dispatch-e2e-record"\n' > "$root/.github/scripts/dispatch-browser-alone-record.sh"
  printf '#!/bin/sh\nexit 0\n' > "$root/packages/envoy/internal/tests3/one-collection.sh"
  printf '#!/bin/sh\nexec sleep 300\n' > "$root/bin/weed"
  cat > "$root/bin/bunx" <<'SH'
#!/usr/bin/env bash
if [ "${2:-}" = merge-reports ]; then
  blobs=${*: -1}
  printf '{"stats": {"expected": %s, "unexpected": 0, "flaky": 0, "skipped": 0}}\n' "$(cat "$blobs"/*.zip)" \
    > "${PLAYWRIGHT_JSON_OUTPUT_FILE:-$PLAYWRIGHT_JSON_OUTPUT_NAME}"
  exit 0
fi
printf '%s\n' "$@" > "$STAND_IN_ARGS"
echo "blob=$PLAYWRIGHT_BLOB_OUTPUT_DIR/$PLAYWRIGHT_BLOB_OUTPUT_NAME" >> "$STAND_IN_ARGS"
shard_note=""
for argument in "$@"; do
  case $argument in
    --reporter=*) [[ ,${argument#--reporter=}, == *,json,* ]] && echo '{"suites": []}' > "$PLAYWRIGHT_JSON_OUTPUT_FILE" ;;
    --shard=*)
      shard=${argument#--shard=}
      shard_note=", shard ${shard%/*} of ${shard#*/}"
      if [ -n "${DISPATCH_E2E_LEG_ROWS_DIR:-}" ]; then
        printf '["chromium","e2e/a.e2e.ts","row %s"]\n' 1 2 3 4 5 6 > "$DISPATCH_E2E_LEG_ROWS_DIR/shard-${shard%/*}.selection.jsonl"
        printf '["chromium","e2e/a.e2e.ts","row %s"]\n' 1 2 3 > "$DISPATCH_E2E_LEG_ROWS_DIR/shard-${shard%/*}.ran.jsonl"
      fi
      ;;
  esac
done
if [ "${STAND_IN_BLOB:-}" != none ]; then
  mkdir -p "$PLAYWRIGHT_BLOB_OUTPUT_DIR"
  echo 3 > "$PLAYWRIGHT_BLOB_OUTPUT_DIR/$PLAYWRIGHT_BLOB_OUTPUT_NAME"
fi
echo "Running 3 tests using 4 workers$shard_note"
exit "${STAND_IN_STATUS:-0}"
SH
  chmod +x "$root"/.github/scripts/*.sh "$root/packages/envoy/internal/tests3/one-collection.sh" "$root/bin/weed" "$root/bin/bunx"
}

# run_suite <root> <suite> <argument>...: that suite from packages/dispatch, as its target runs it
# there through dispatch-browser-target.sh, which exports PLAYWRIGHT_JSON_OUTPUT_FILE.
run_suite() {
  local root=$1 suite=$2
  shift 2
  set +e
  out=$(cd "$root/packages/dispatch" &&
    PATH="$root/bin:$PATH" STAND_IN_ARGS="$root/args.txt" \
      TEST_TMPDIR="$root/test/tmp" TEST_UNDECLARED_OUTPUTS_DIR="$root/test/outputs" \
      PLAYWRIGHT_JSON_OUTPUT_FILE="$root/test/outputs/playwright-report.json" \
      "$root/.github/scripts/$suite" "$@" 2>&1)
  status=$?
  set -e
}

echo "case: the shard leg runs the json reporter into the file Bazel keeps, and checks its own outputs"
root=$(checkout shard)
outputs="$root/test/outputs"
leg_stand_ins "$root"
run_suite "$root" dispatch-browser-shard-suite.sh 1 full 1012 6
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
check "checks the rows its blob report holds against the count it printed" \
  "$(contains "$out" "^leg shard-1: read $outputs/blob-report/report-shard-1.zip (3 rows) against $outputs/rows/shard-1.txt (3 printed)$")"

echo "case: a shard leg whose run passed and wrote no blob report fails on its own check"
root=$(checkout shard-no-blob)
leg_stand_ins "$root"
STAND_IN_BLOB=none run_suite "$root" dispatch-browser-shard-suite.sh 1 full 1012 6
check "fails" "$(is "$status" 1)"
check "names the blob report it lacks" \
  "$(contains "$out" "^::error::leg shard-1 is missing its blob report $root/test/outputs/blob-report/report-shard-1.zip$")"

echo "case: a shard leg whose run failed keeps the run's status, and still checks its own outputs"
root=$(checkout shard-failed)
leg_stand_ins "$root"
STAND_IN_STATUS=3 STAND_IN_BLOB=none run_suite "$root" dispatch-browser-shard-suite.sh 1 full 1012 6
check "exits 3, the run's status" "$(is "$status" 3)"
check "and names the blob report it lacks" "$(contains "$out" '^::error::leg shard-1 is missing its blob report ')"

echo "case: the alone leg checks its own outputs, which hold no row lists"
root=$(checkout alone)
outputs="$root/test/outputs"
leg_stand_ins "$root"
run_suite "$root" dispatch-browser-alone-suite.sh webkit-alone 1012
check "exits 0" "$(is "$status" 0)"
check "checks the rows its blob report holds against the count it printed" \
  "$(contains "$out" "^leg alone-webkit-alone: read $outputs/blob-report/report-alone-webkit-alone.zip (3 rows) against $outputs/rows/alone-webkit-alone.txt (3 printed)$")"
check "and leaves the JSON report of the run as the run wrote it" \
  "$(is "$(cat "$outputs/playwright-report.json" 2>/dev/null)" '{"suites": []}')"
root=$(checkout alone-no-blob)
leg_stand_ins "$root"
STAND_IN_BLOB=none run_suite "$root" dispatch-browser-alone-suite.sh webkit-alone 1012
check "with no blob report: fails" "$(is "$status" 1)"
check "with no blob report: names it" \
  "$(contains "$out" "^::error::leg alone-webkit-alone is missing its blob report $root/test/outputs/blob-report/report-alone-webkit-alone.zip$")"

summary "dispatch-browser-target.sh, the shard suite's reporters and the suites' own check"
