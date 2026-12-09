#!/usr/bin/env bash
# Tests for .github/scripts/dispatch-browser-target.sh, what every Dispatch browser target runs
# before its leg, for the suites the browser targets run through it: the reporters of the shard
# and alone suites and the own check each runs at its end of its blob report against the count it
# printed (.github/scripts/dispatch-browser-own-check.sh), and the row check that the embedder,
# ask-card, multiprocess and visual suites make of each Playwright run against the `--list` of
# its declared selection; and the class case: every browser target that configurations.json names
# makes the row comparison of its kind.
#
# Each case copies the scripts under test into a miniature checkout under a temporary directory,
# with stand-in binaries, a stand-in dashboard and a stand-in bun, docker and weed first on PATH,
# and runs one as a target runs it under bazel test, with TEST_TMPDIR and
# TEST_UNDECLARED_OUTPUTS_DIR set. Every suite runs Playwright through the target's own Bun, which
# holds no bunx, so the stand-in bun, given `x playwright`, runs the stand-in Playwright. The
# suites' cases hold the json reporter to its place in the reporter list and the JSON report to the
# file Bazel keeps as test.outputs/playwright-report.json: the stand-in Playwright writes the
# report where PLAYWRIGHT_JSON_OUTPUT_FILE names it only when `json` is a reporter it was given, as
# Playwright does. It writes the blob report the same way, when `blob` is one, and that report is a
# real one Playwright 1.64.1 wrote, printed beside the list reporter's output of the same run
# (testdata/browser-rows/README.md), so the own check is held to Playwright's own format. What it
# prints for the other three suites, a run's output and a `--list`'s, is Playwright 1.64.1's output
# too (testdata/browser-list-rows/README.md). The visual suite's cases run the real
# e2e/visual-run.sh, with Bun's and Docker's parts stood in for.
#
# The shard and alone suites' cases run the real .github/scripts/dispatch-browser-own-check.sh over
# what the stand-in run wrote: that blob report, the count the suite wrote and, for a shard leg,
# the shard reporter's two row lists. The own check over every fault of its own is
# .github/scripts/dispatch-browser-own-check.test.sh's.
#
# The class case's members are every //packages/dispatch:e2e_* pattern of each pattern set of
# .github/ci/configurations.json whose from starts with dispatch-browser/ or dispatch-browser-pr/,
# read from the file (the dispatch-two-builds/browser targets are outside the class, Decision 37).
# packages/dispatch/BUILD.bazel builds each browser target's suite from one dictionary, target name
# to suite script (`packages/dispatch/BUILD.bazel#_E2E_BROWSER_SUITES`), which its genrule
# e2e_browser_suites writes as packages/dispatch/e2e-browser-suites.json, one JSON object:
# {"e2e_full_shard_1": "dispatch-browser-shard-suite.sh", ...}. Under Bazel the case reads that
# file, which the target holds. A run from a checkout, where no genrule ran, reads the same
# dictionary out of BUILD.bazel with python3's ast, which the dictionary's literal form allows, so
# both read the one dictionary the targets' commands take their suites from. For each member the
# case fails, naming it, where the dictionary has no suite for it, where its suite is none of the
# five that compare rows (the shard and alone suites a blob report's rows against the count the run
# printed, the package, multiprocess and visual suites the rows the list reporter gave a final
# result against the `--list` of their selection), or where its suite, run here as its target runs
# it under stand-ins, does not pass a leg report that holds each of the three rows its leg selects
# and fail one that omits one of them. A browser target added later to either source fails it
# until it is wired to a comparison.
#
# Run from anywhere: .github/scripts/dispatch-browser-target.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

source "$script_dir/test-lib.sh"

# checkout <name>: a miniature checkout with the scripts under test, the stand-ins on its own PATH
# directory, six stand-in binaries and a dashboard; prints its root.
checkout() {
  local root="$work/$1"
  mkdir -p "$root/.github/scripts" "$root/packages/dispatch/e2e" "$root/packages/envoy/internal/tests3" \
    "$root/packages/contracts/src" "$root/bin" "$root/bazel-out/e2e-bin" "$root/bazel-out/dashboard/web" \
    "$root/test/tmp" "$root/test/outputs"
  cp "$script_dir/dispatch-browser-target.sh" "$script_dir/dispatch-browser-shard-suite.sh" \
    "$script_dir/dispatch-browser-alone-suite.sh" "$script_dir/dispatch-browser-package-suite.sh" \
    "$script_dir/dispatch-browser-multiprocess-suite.sh" "$script_dir/dispatch-browser-visual-suite.sh" \
    "$script_dir/dispatch-browser-list-rows.sh" "$script_dir/dispatch-browser-own-check.sh" "$root/.github/scripts/"
  cp "$repo_root/packages/dispatch/e2e/visual-run.sh" "$root/packages/dispatch/e2e/"
  chmod +x "$root/packages/dispatch/e2e/visual-run.sh"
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

# leg_neighbours <root>: the stand-ins of what a leg's suite runs beside Playwright, each made
# executable with the checkout: the wait for the store, the sampler, the shard and alone records,
# main's history fetch, one collection of tests3 and weed.
leg_neighbours() {
  local record
  printf '#!/bin/sh\nexit 0\n' > "$1/.github/scripts/dispatch-browser-wait-for-store.sh"
  printf '#!/bin/sh\n[ "$1" != sample ] || exec sleep 300\n' > "$1/.github/scripts/dispatch-browser-samples.sh"
  for record in shard alone; do
    printf '#!/bin/sh\nmkdir -p "$RUNNER_TEMP/dispatch-e2e-record"\n' > "$1/.github/scripts/dispatch-browser-$record-record.sh"
  done
  printf '#!/bin/sh\nexit 0\n' > "$1/.github/scripts/fetch-main-history.sh"
  printf '#!/bin/sh\nexit 0\n' > "$1/packages/envoy/internal/tests3/one-collection.sh"
  printf '#!/bin/sh\nexec sleep 300\n' > "$1/bin/weed"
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

# Real Playwright 1.64.1 blob reports, each beside the list reporter's output of the same run
# (testdata/browser-rows/README.md): retried.*, six rows and seven results, one row flaky and two
# skipped; failed.*, the same six rows with one failed.
fixtures="$script_dir/testdata/browser-rows"
# Playwright 1.64.1's output of runs of one three-row selection and of its `--list`
# (testdata/browser-list-rows/README.md): skip.txt, 2 passed and a row that skipped itself;
# none.txt, every row skipped itself; failed.txt, a row failed; filtered.txt, skip.txt's run with
# `--grep-invert=row 3` on its command; and two listings, of three rows (list.txt) and of the two
# that filter leaves (list-filtered.txt).
listings="$script_dir/testdata/browser-list-rows"

# suite_checkout <name>: a checkout as `checkout` makes it, with a stand-in for each of a leg's
# neighbours (the store's wait and check, the sampler, the two records, the history fetch, weed)
# and a stand-in Playwright, which `bun x playwright` runs, `bun run <script> --` runs as
# package.json's script would, and docker runs as e2e/visual-run.sh's container would. The
# stand-in Playwright appends each call to $STAND_IN_CALLS: how it was run, the variables of the
# environment that pick a multiprocess run's rows, and its arguments. A `--list` prints
# $STAND_IN_LIST and exits $STAND_IN_LIST_STATUS. A `merge-reports`, which only the multiprocess
# suite runs, over a directory that holds no blob report since its stand-in runs write none, writes
# `{"suites": []}` where Playwright's json reporter would. A run records its arguments in
# $STAND_IN_ARGS, writes the JSON report where Playwright would when `json` is among its
# reporters, copies $STAND_IN_BLOB where the blob report goes when `blob` is among them and
# $STAND_IN_BLOB is not empty, writes the shard reporter's two row lists where it is sharded and
# DISPATCH_E2E_LEG_ROWS_DIR names a directory, prints $STAND_IN_LOG as Playwright's output and
# exits $STAND_IN_STATUS. A run or a `--list` that carries `--grep-invert=row 3` prints what
# Playwright printed for that filter instead (filtered.txt and list-filtered.txt). The docker
# stand-in prints none.txt, every row skipped, where no DISPATCH_E2E_VISUAL_SEED reaches the
# container, as each row of visual.e2e.ts skips itself without one. Prints the checkout's root.
suite_checkout() {
  local root
  root=$(checkout "$1")
  leg_neighbours "$root"
  cat > "$root/bin/playwright-stand-in" <<'SH'
#!/usr/bin/env bash
{
  printf 'call: via=%s' "$STAND_IN_VIA"
  for name in PLAYWRIGHT_BLOB_OUTPUT_NAME DISPATCH_E2E_WEB_DIST_B DISPATCH_E2E_PG_STALL_DIR \
    DISPATCH_E2E_PROCESSES DISPATCH_E2E_SIGNIN; do
    [ -z "${!name:-}" ] || printf ' %s=%s' "$name" "${!name}"
  done
  printf ' args:'
  printf ' %s' "$@"
  echo
} >> "$STAND_IN_CALLS"
filtered=false
for argument in "$@"; do
  [ "$argument" != "--grep-invert=row 3" ] || filtered=true
done
case " $* " in
  *" --list "*)
    if $filtered; then cat "$STAND_IN_LISTINGS/list-filtered.txt"; else cat "$STAND_IN_LIST"; fi
    exit "$STAND_IN_LIST_STATUS"
    ;;
  " merge-reports "*)
    echo '{"suites": []}' > "${PLAYWRIGHT_JSON_OUTPUT_FILE:-$PLAYWRIGHT_JSON_OUTPUT_NAME}"
    exit 0
    ;;
esac
printf '%s\n' "$@" > "$STAND_IN_ARGS"
echo "blob=${PLAYWRIGHT_BLOB_OUTPUT_DIR:-}/${PLAYWRIGHT_BLOB_OUTPUT_NAME:-}" >> "$STAND_IN_ARGS"
for argument in "$@"; do
  case $argument in
    --reporter=*)
      reporters=,${argument#--reporter=},
      [[ $reporters == *,json,* ]] && echo '{"suites": []}' > "$PLAYWRIGHT_JSON_OUTPUT_FILE"
      if [[ $reporters == *,blob,* && -n $STAND_IN_BLOB ]]; then
        mkdir -p "$PLAYWRIGHT_BLOB_OUTPUT_DIR"
        cp "$STAND_IN_BLOB" "$PLAYWRIGHT_BLOB_OUTPUT_DIR/$PLAYWRIGHT_BLOB_OUTPUT_NAME"
      fi
      ;;
    --shard=*)
      shard=${argument#--shard=}
      if [ -n "${DISPATCH_E2E_LEG_ROWS_DIR:-}" ]; then
        mkdir -p "$DISPATCH_E2E_LEG_ROWS_DIR"
        for list in selection ran; do
          printf '["chromium","e2e/rows.e2e.ts","row %s"]\n' 1 2 3 4 5 6 \
            > "$DISPATCH_E2E_LEG_ROWS_DIR/shard-${shard%/*}.$list.jsonl"
        done
      fi
      ;;
  esac
done
if $filtered; then cat "$STAND_IN_LISTINGS/filtered.txt"; else cat "$STAND_IN_LOG"; fi
exit "$STAND_IN_STATUS"
SH
  cat > "$root/bin/bun" <<'SH'
#!/usr/bin/env bash
case $1 in
  # `bun x playwright`: how every suite runs Playwright.
  x)
    [ "${2:-}" = playwright ] || { echo "stand-in bun: not bun x playwright: $*" >&2; exit 2; }
    shift 2
    STAND_IN_VIA="bun x playwright" exec "$(dirname "$0")/playwright-stand-in" "$@"
    ;;
  run)
    script=$2
    shift 2
    [ "${1:-}" != -- ] || shift
    STAND_IN_VIA="bun run $script" exec "$(dirname "$0")/playwright-stand-in" "$@"
    ;;
  # e2e/visual-run.sh's stack: its variables, then up until it is signalled; and its seed.
  e2e/harness-up.ts)
    echo "export DISPATCH_E2E_REUSE_SERVERS=1"
    exec sleep 300
    ;;
  e2e/visual-seed.ts) echo '{}' > "$2" ;;
  *)
    echo "stand-in bun: nothing stands in for bun $*" >&2
    exit 2
    ;;
esac
SH
  cat > "$root/bin/docker" <<'SH'
#!/usr/bin/env bash
seeded=false
for argument in "$@"; do
  case $argument in
    DISPATCH_E2E_VISUAL_SEED=?*) seeded=true ;;
  esac
done
$seeded || STAND_IN_LOG=$STAND_IN_LISTINGS/none.txt
STAND_IN_VIA=docker exec "$(dirname "$0")/playwright-stand-in" "$@"
SH
  chmod +x "$root"/.github/scripts/*.sh "$root/packages/envoy/internal/tests3/one-collection.sh" "$root"/bin/*
  echo "$root"
}

# run_suite <root> <log> <blob> <code> <suite> <argument>...: dispatch-browser-<suite>-suite.sh
# from packages/dispatch, as dispatch-browser-target.sh runs it, with the stand-in Playwright
# printing <log> for a run, writing <blob> as the blob report (none where <blob> is empty) and
# exiting <code>, and printing list.txt for a `--list` and exiting $list_status (0 unless a case
# sets it).
list_status=0
run_suite() {
  local root=$1 log=$2 blob=$3 code=$4 suite=$5
  shift 5
  set +e
  out=$(cd "$root/packages/dispatch" &&
    PATH="$root/bin:$PATH" STAND_IN_ARGS="$root/args.txt" STAND_IN_CALLS="$root/calls.txt" STAND_IN_LOG="$log" \
      STAND_IN_BLOB="$blob" STAND_IN_STATUS="$code" STAND_IN_LIST="$listings/list.txt" STAND_IN_LISTINGS="$listings" \
      STAND_IN_LIST_STATUS="$list_status" \
      TEST_TMPDIR="$root/test/tmp" TEST_UNDECLARED_OUTPUTS_DIR="$root/test/outputs" TMPDIR="$root/test/tmp" \
      PLAYWRIGHT_JSON_OUTPUT_FILE="$root/test/outputs/playwright-report.json" \
      "$root/.github/scripts/dispatch-browser-$suite-suite.sh" "$@" 2>&1)
  status=$?
  set -e
}

# suite_cases <suite> <leg> <reporters> <argument>...: the cases of dispatch-browser-<suite>-suite.sh
# run with <argument>...: <leg> is the name its blob report and its row count take, and <reporters>
# the reporter list it must name. Each case's checkout is its own, since the stand-in Playwright,
# unlike Playwright's blob reporter, empties no blob report directory a run before it wrote.
suite_cases() {
  local suite=$1 leg=$2 reporters=$3 root outputs blob count
  shift 3
  # leg_checkout <case>: a checkout for the case, and its outputs, blob report and row count.
  leg_checkout() {
    root=$(suite_checkout "$suite-$1")
    outputs="$root/test/outputs"
    blob="$outputs/blob-report/report-$leg.zip"
    count="$outputs/rows/$leg.txt"
  }

  echo "case: the $suite leg's blob report holds a result for each row it printed"
  leg_checkout equal
  run_suite "$root" "$fixtures/retried.txt" "$fixtures/retried.zip" 0 "$suite" "$@"
  check "exits 0" "$(is "$status" 0)"
  check "runs Playwright through the target's own Bun (bun x), as the browser image carries no bunx" \
    "$(contains "$(cat "$root/calls.txt")" "^call: via=bun x playwright PLAYWRIGHT_BLOB_OUTPUT_NAME=report-$leg.zip args: test --config e2e/playwright.config.ts ")"
  check "names json among the reporters, beside list and blob" \
    "$(contains "$(cat "$root/args.txt")" "^--reporter=$reporters$")"
  check "writes the JSON report at the top of the test's undeclared outputs, which the own check leaves as the run wrote it" \
    "$(is "$(cat "$outputs/playwright-report.json" 2>/dev/null)" '{"suites": []}')"
  check "writes its blob report there too, named for the leg" \
    "$(contains "$(cat "$root/args.txt")" "^blob=$blob$")"
  check "keeps the traces of failed rows there" "$(contains "$(cat "$root/args.txt")" "^$outputs/test-results$")"
  check "writes the row count it printed" "$(is "$(cat "$count")" 6)"
  check "the own check reads the report's rows against the count, equal, with their files: a retried row is one row, a skipped row a row" \
    "$(contains "$out" "^leg $leg: read $blob (6 rows) against $count (6 printed)$")"
  check "keeps its record" "$(is "$([ -d "$outputs/record" ] && echo kept)" kept)"

  echo "case: the $suite leg's blob report holds one row fewer than the count it printed"
  leg_checkout fewer
  echo 'Running 7 tests using 1 worker' > "$root/log.txt"
  run_suite "$root" "$root/log.txt" "$fixtures/retried.zip" 0 "$suite" "$@"
  check "fails" "$(is "$status" 1)"
  check "names both numbers and both files" \
    "$(contains "$out" "^::error::leg $leg blob report $blob holds 6 rows, against 7 printed in $count$")"
  check "keeps its record all the same" "$(is "$([ -d "$outputs/record" ] && echo kept)" kept)"

  echo "case: the $suite leg's run wrote no blob report"
  leg_checkout missing
  run_suite "$root" "$fixtures/retried.txt" "" 0 "$suite" "$@"
  check "fails" "$(is "$status" 1)"
  check "names the missing report" \
    "$(contains "$out" "^::error::leg $leg is missing its blob report $blob$")"

  echo "case: the $suite leg's blob report is no zip"
  leg_checkout unreadable
  run_suite "$root" "$fixtures/retried.txt" "$fixtures/retried.txt" 0 "$suite" "$@"
  check "fails" "$(is "$status" 1)"
  check "names the report it cannot read" \
    "$(contains "$out" "^::error::leg $leg cannot read its blob report $blob$")"

  echo "case: the $suite leg's run printed no count"
  leg_checkout no-count
  : > "$root/log.txt"
  run_suite "$root" "$root/log.txt" "$fixtures/retried.zip" 0 "$suite" "$@"
  check "fails" "$(is "$status" 1)"
  check "says it cannot read its count back" \
    "$(contains "$out" "^::error::leg $leg cannot read its own count back from $count$")"

  echo "case: a failed run of the $suite leg keeps its own status"
  leg_checkout failed
  run_suite "$root" "$fixtures/failed.txt" "$fixtures/failed.zip" 1 "$suite" "$@"
  check "exits 1, the run's own status, though the own check passed" "$(is "$status" 1)"
  check "counts the failed row as a row" \
    "$(contains "$out" "^leg $leg: read $blob (6 rows) against $count (6 printed)$")"
  leg_checkout interrupted
  run_suite "$root" "$fixtures/retried.txt" "" 130 "$suite" "$@"
  check "an interrupted run with no blob report exits 130, its own status, not the own check's 1" "$(is "$status" 130)"
  check "and the own check still ran, naming the blob report it lacks" \
    "$(contains "$out" "^::error::leg $leg is missing its blob report $blob$")"
}

suite_cases shard shard-1 'list,blob,json,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts' 1 full 1012 6
suite_cases alone alone-chromium-alone 'list,blob,json,./e2e/failure-reporter.ts' chromium-alone 1012

# The rows of each run of the embedder, ask-card, multiprocess and visual legs, against their listing. The
# line each run's row check prints: rows_line <run> <log> <listing> <counts>, with <counts> as
# dispatch-browser-list-rows.sh writes them, `2 passed, 0 flaky, 1 skipped, 0 failed`.
rows_line() {
  echo "^rows: $1: the list reporter gave 3 rows a final result in $2 ($4); $3 counts 3 in the selection$"
}

for package_suite in embedder ask-card; do
  echo "case: the $package_suite leg's run gives each row of its selection a final result, one row having skipped itself"
  root=$(suite_checkout "$package_suite")
  run_suite "$root" "$listings/skip.txt" "" 0 package "$package_suite"
  check "exits 0" "$(is "$status" 0)"
  check "prints both numbers and both files on one line" \
    "$(contains "$out" "$(rows_line "$package_suite" "$root/test/tmp/playwright-log.txt" "$root/test/tmp/playwright-list.txt" "2 passed, 0 flaky, 1 skipped, 0 failed")")"

  echo "case: a copy of the $package_suite leg whose run's command carries a filter its selection does not"
  root=$(suite_checkout "$package_suite-filtered")
  copy="$root/.github/scripts/dispatch-browser-package-suite.sh"
  sed -i 's/^{ "${selection\[@\]}" --reporter=/{ "${selection[@]}" "--grep-invert=row 3" --reporter=/' "$copy"
  run_suite "$root" "$listings/skip.txt" "" 0 package "$package_suite"
  check "fails" "$(is "$status" 1)"
  check "names the rows its run reported and its selection's count" \
    "$(contains "$out" "^::error::rows: $package_suite: the list reporter gave 2 rows a final result in .*; .* counts 3 in the selection; they differ$")"

  echo "case: a failed run of the $package_suite leg keeps its own status"
  root=$(suite_checkout "$package_suite-failed")
  run_suite "$root" "$listings/failed.txt" "" 1 package "$package_suite"
  check "exits 1, the run's own status, though the row check passed" "$(is "$status" 1)"
  check "counts the failed row as a row" \
    "$(contains "$out" "$(rows_line "$package_suite" "$root/test/tmp/playwright-log.txt" "$root/test/tmp/playwright-list.txt" "1 passed, 0 flaky, 1 skipped, 1 failed")")"

  echo "case: a run of the $package_suite leg in which no row passed or was flaky"
  root=$(suite_checkout "$package_suite-none")
  run_suite "$root" "$listings/none.txt" "" 0 package "$package_suite"
  check "fails" "$(is "$status" 1)"
  check "says so" "$(contains "$out" "^::error::rows: $package_suite: .*; no row passed or was flaky$")"
done

echo "case: the multiprocess leg's three runs, each held to the --list of its own selection"
root=$(suite_checkout multiprocess)
run_suite "$root" "$listings/skip.txt" "" 0 multiprocess "$root/previous"
calls=$(cat "$root/calls.txt")
stall="$root/test/tmp/pg-stall"
check "exits 0" "$(is "$status" 0)"
check "runs the two-builds rows with B's dashboard and their filter" \
  "$(contains "$calls" "^call: via=bun run e2e:multiprocess:run PLAYWRIGHT_BLOB_OUTPUT_NAME=two-builds.zip DISPATCH_E2E_WEB_DIST_B=$root/previous/web args: two-builds.multiprocess --reporter=list,blob,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts --output $root/test/outputs/test-results/two-builds$")"
check "lists them with the same environment and filter" \
  "$(contains "$calls" "^call: via=bun run e2e:multiprocess:run DISPATCH_E2E_WEB_DIST_B=$root/previous/web args: two-builds.multiprocess --list --reporter=list$")"
check "lists the dashboard rows with the disk stall" \
  "$(contains "$calls" "^call: via=bun run e2e:multiprocess:run DISPATCH_E2E_PG_STALL_DIR=$stall args: --list --reporter=list$")"
check "lists the sign-in rows with two processes and the OIDC sign-in" \
  "$(contains "$calls" "^call: via=bun x playwright DISPATCH_E2E_PG_STALL_DIR=$stall DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc args: test --config e2e/playwright.config.ts --list --reporter=list$")"
for run in two-builds dashboard sign-in; do
  check "prints the $run run's line" \
    "$(contains "$out" "$(rows_line "$run" "$root/test/tmp/$run.log" "$root/test/tmp/$run.list" "2 passed, 0 flaky, 1 skipped, 0 failed")")"
done
check "merges the runs into the JSON report" "$(is "$(cat "$root/test/outputs/playwright-report.json" 2>/dev/null)" '{"suites": []}')"

echo "case: a multiprocess run in which no row passed or was flaky stops the leg"
root=$(suite_checkout multiprocess-none)
run_suite "$root" "$listings/none.txt" "" 0 multiprocess "$root/previous"
check "fails" "$(is "$status" 1)"
check "names the run" "$(contains "$out" "^::error::rows: two-builds: .*; no row passed or was flaky$")"
check "and starts no later run" "$(is "$(grep -c 'PLAYWRIGHT_BLOB_OUTPUT_NAME=' "$root/calls.txt")" 1)"

echo "case: a failed multiprocess run keeps its own status"
root=$(suite_checkout multiprocess-failed)
run_suite "$root" "$listings/failed.txt" "" 1 multiprocess "$root/previous"
check "exits 1, the run's own status, though the row check passed" "$(is "$status" 1)"
check "counts the failed row as a row" \
  "$(contains "$out" "$(rows_line two-builds "$root/test/tmp/two-builds.log" "$root/test/tmp/two-builds.list" "1 passed, 0 flaky, 1 skipped, 1 failed")")"
check "and starts no later run" "$(is "$(grep -c 'PLAYWRIGHT_BLOB_OUTPUT_NAME=' "$root/calls.txt")" 1)"

echo "case: the visual leg's run, seeded, gives each row of its selection a final result"
root=$(suite_checkout visual)
run_suite "$root" "$listings/skip.txt" "" 0 visual 1012
calls=$(cat "$root/calls.txt")
selection="--config e2e/playwright.config.ts --project=visual --project=visual-phone"
check "exits 0" "$(is "$status" 0)"
check "runs Playwright in the container with the seed and the leg's selection" \
  "$(contains "$calls" "^call: via=docker args: run .* -e DISPATCH_E2E_VISUAL_SEED=/tmp/dispatch-visual-seed.json .* node node_modules/@playwright/test/cli.js test $selection $selection --reporter=list,json,./e2e/failure-reporter.ts --output $root/test/outputs/test-results$")"
check "lists that selection on the host, through the target's own Bun (bun x)" \
  "$(contains "$calls" "^call: via=bun x playwright args: test $selection --list --reporter=list$")"
check "writes the JSON report" "$(is "$(cat "$root/test/outputs/playwright-report.json" 2>/dev/null)" '{"suites": []}')"
check "prints both numbers and both files on one line" \
  "$(contains "$out" "$(rows_line visual "$root/test/tmp/playwright-log.txt" "$root/test/tmp/playwright-list.txt" "2 passed, 0 flaky, 1 skipped, 0 failed")")"

echo "case: a copy of the visual leg whose container gets no DISPATCH_E2E_VISUAL_SEED"
root=$(suite_checkout visual-unseeded)
copy="$root/packages/dispatch/e2e/visual-run.sh"
sed -i '/-e "DISPATCH_E2E_VISUAL_SEED=/d' "$copy"
check "the copy sets no seed" "$(is "$(grep -c 'DISPATCH_E2E_VISUAL_SEED=\$seed_in_container' "$copy")" 0)"
run_suite "$root" "$listings/skip.txt" "" 0 visual 1012
check "fails, every row having skipped itself" "$(is "$status" 1)"
check "says no row passed or was flaky" \
  "$(contains "$out" "^::error::rows: visual: the list reporter gave 3 rows a final result in .* (0 passed, 0 flaky, 3 skipped, 0 failed); .* counts 3 in the selection; no row passed or was flaky$")"

echo "case: a failed visual run keeps its own status"
root=$(suite_checkout visual-failed)
run_suite "$root" "$listings/failed.txt" "" 1 visual 1012
check "exits 1, the run's own status, though the row check passed" "$(is "$status" 1)"
check "counts the failed row as a row" \
  "$(contains "$out" "$(rows_line visual "$root/test/tmp/playwright-log.txt" "$root/test/tmp/playwright-list.txt" "1 passed, 0 flaky, 1 skipped, 1 failed")")"

echo "case: a listing that printed its selection's count and then failed, while the run passed"
list_status=1
for suite in embedder ask-card multiprocess visual; do
  root=$(suite_checkout "$suite-listing-failed")
  suite_script=$suite
  case $suite in
    embedder | ask-card) suite_script=package; args=("$suite") ;;
    multiprocess) args=("$root/previous") ;;
    visual) args=(1012) ;;
  esac
  run_suite "$root" "$listings/skip.txt" "" 0 "$suite_script" "${args[@]}"
  check "$suite: fails, though the count it printed is the run's" "$(is "$status" 1)"
  check "$suite: names the listing's status" "$(contains "$out" "^::error::rows: [a-z-]*: .*exited 1, so its count is no count")"
  if [ "$suite" = multiprocess ]; then
    check "$suite: and starts no later run" "$(is "$(grep -c 'PLAYWRIGHT_BLOB_OUTPUT_NAME=' "$root/calls.txt")" 1)"
  fi
done
list_status=0

# class_checkout <name>: a checkout as `checkout` makes it, holding every dispatch-browser-*.sh
# beside this harness and e2e/visual-run.sh, with a stand-in for each of a leg's neighbours (the
# store's wait, the sampler, the two records, the history fetch, the collection check, weed) and a
# stand-in Playwright, which `bun x playwright` runs, `bun run <script> --` runs as package.json's
# script would, and docker runs as e2e/visual-run.sh's container would. The leg selects three
# rows, and a run reports $STAND_IN_REPORTED of them: it prints the selection's count as
# Playwright's `Running N tests` line, the rows it ran as the list reporter's lines and its
# summary, writes the JSON report where Playwright would when `json` is a reporter, a real
# Playwright 1.64.1 blob report of as many rows when `blob` is one (the own check's fixtures in
# testdata/dispatch-browser-own-check: report-shard-1.zip, three rows, and report-shard-1-short.zip,
# two), and for a sharded run the shard reporter's two row lists where DISPATCH_E2E_LEG_ROWS_DIR
# names a directory. A `--list` prints the three rows and `Total: 3 tests in 1 file`, and a
# `merge-reports`, the multiprocess suite's, writes `{"suites": []}` where the json reporter would.
# Prints the checkout's root.
class_checkout() {
  local root suite copied=()
  root=$(checkout "$1")
  for suite in "$script_dir"/dispatch-browser-*.sh; do
    case $suite in
      *.test.sh) ;;
      *) copied+=("$suite") ;;
    esac
  done
  cp "${copied[@]}" "$root/.github/scripts/"
  leg_neighbours "$root"
  mkdir -p "$root/previous/web"
  cat > "$root/bin/playwright-stand-in" <<'SH'
#!/usr/bin/env bash
selected=3
reported=${STAND_IN_REPORTED:?}
rows() { for row in $(seq "$1"); do printf '["chromium","e2e/rows.e2e.ts","row %s"]\n' "$row"; done; }
case " $* " in
  *" merge-reports "*)
    echo '{"suites": []}' > "${PLAYWRIGHT_JSON_OUTPUT_FILE:-$PLAYWRIGHT_JSON_OUTPUT_NAME}"
    exit 0
    ;;
  *" --list "*)
    for row in $(seq "$selected"); do echo "  [chromium] › e2e/rows.e2e.ts:$row:1 › row $row"; done
    echo "Total: $selected tests in 1 file"
    exit 0
    ;;
esac
echo "Running $selected tests using 1 worker"
for argument in "$@"; do
  case $argument in
    --reporter=*)
      reporters=,${argument#--reporter=},
      [[ $reporters != *,json,* ]] || echo '{"suites": []}' > "$PLAYWRIGHT_JSON_OUTPUT_FILE"
      if [[ $reporters == *,blob,* ]]; then
        mkdir -p "$PLAYWRIGHT_BLOB_OUTPUT_DIR"
        blob=report-shard-1-short.zip
        [ "$reported" -ne "$selected" ] || blob=report-shard-1.zip
        cp "$STAND_IN_BLOBS/$blob" "$PLAYWRIGHT_BLOB_OUTPUT_DIR/${PLAYWRIGHT_BLOB_OUTPUT_NAME:-report.zip}"
      fi
      ;;
    --shard=*)
      shard=${argument#--shard=}
      if [ -n "${DISPATCH_E2E_LEG_ROWS_DIR:-}" ]; then
        mkdir -p "$DISPATCH_E2E_LEG_ROWS_DIR"
        rows "$selected" > "$DISPATCH_E2E_LEG_ROWS_DIR/shard-${shard%/*}.selection.jsonl"
        rows "$reported" > "$DISPATCH_E2E_LEG_ROWS_DIR/shard-${shard%/*}.ran.jsonl"
      fi
      ;;
  esac
done
for row in $(seq "$reported"); do echo "  ✓  $row [chromium] › e2e/rows.e2e.ts:$row:1 › row $row (10ms)"; done
echo
echo "  $reported passed (1.0s)"
SH
  cat > "$root/bin/bun" <<'SH'
#!/usr/bin/env bash
case $1 in
  x)
    [ "${2:-}" = playwright ] || { echo "stand-in bun: not bun x playwright: $*" >&2; exit 2; }
    shift 2
    exec "$(dirname "$0")/playwright-stand-in" "$@"
    ;;
  run)
    if [ "$2" = build:dispatch ]; then mkdir -p dist && echo built > dist/index.js && exit 0; fi
    shift 2
    [ "${1:-}" != -- ] || shift
    exec "$(dirname "$0")/playwright-stand-in" "$@"
    ;;
  # e2e/visual-run.sh's stack: its variables, then up until it is signalled; and its seed.
  e2e/harness-up.ts)
    echo "export DISPATCH_E2E_REUSE_SERVERS=1"
    exec sleep 300
    ;;
  e2e/visual-seed.ts) echo '{}' > "$2" ;;
  *)
    echo "stand-in bun: nothing stands in for bun $*" >&2
    exit 2
    ;;
esac
SH
  printf '#!/usr/bin/env bash\nexec "$(dirname "$0")/playwright-stand-in" "$@"\n' > "$root/bin/docker"
  chmod +x "$root"/.github/scripts/*.sh "$root/packages/envoy/internal/tests3/one-collection.sh" "$root"/bin/*
  echo "$root"
}

# class_run <root> <reported> <suite> <argument>...: that suite from packages/dispatch, as its
# target runs it there through dispatch-browser-target.sh, which exports PLAYWRIGHT_JSON_OUTPUT_FILE,
# with the stand-in Playwright reporting <reported> of the three rows the leg selects.
class_run() {
  local root=$1 reported=$2 suite=$3
  shift 3
  set +e
  out=$(cd "$root/packages/dispatch" &&
    PATH="$root/bin:$PATH" STAND_IN_REPORTED="$reported" STAND_IN_CALLS="$root/calls.txt" \
      STAND_IN_BLOBS="$script_dir/testdata/dispatch-browser-own-check" \
      TEST_TMPDIR="$root/test/tmp" TEST_UNDECLARED_OUTPUTS_DIR="$root/test/outputs" TMPDIR="$root/test/tmp" \
      PLAYWRIGHT_JSON_OUTPUT_FILE="$root/test/outputs/playwright-report.json" DISPATCH_E2E_PG_CONNECTIONS=1012 \
      "$root/.github/scripts/$suite" "$@" 2>&1)
  status=$?
  set -e
}

echo "case: every browser target that configurations.json names makes the row comparison of its kind"
configurations="$repo_root/.github/ci/configurations.json"
suites="$repo_root/packages/dispatch/e2e-browser-suites.json"
if [ ! -f "$suites" ] && [ -f "$repo_root/packages/dispatch/BUILD.bazel" ]; then
  # A checkout, where no genrule wrote the file: the same dictionary, read out of BUILD.bazel.
  suites="$work/e2e-browser-suites.json"
  python3 - "$repo_root/packages/dispatch/BUILD.bazel" > "$suites" <<'PY' || : > "$suites"
import ast
import json
import sys

for node in ast.parse(open(sys.argv[1], encoding="utf-8").read()).body:
    if isinstance(node, ast.Assign) and [getattr(t, "id", None) for t in node.targets] == ["_E2E_BROWSER_SUITES"]:
        print(json.dumps(ast.literal_eval(node.value)))
        break
PY
fi
mapfile -t members < <(jq -r '.configurations[].pattern_sets[]
  | select((.from | startswith("dispatch-browser/")) or (.from | startswith("dispatch-browser-pr/")))
  | .patterns[] | select(startswith("//packages/dispatch:e2e_"))' "$configurations" | sort -u)
check "configurations.json names browser targets of dispatch-browser and dispatch-browser-pr" "$(is "$((${#members[@]} > 0))" 1)"
# The shard legs' count, which each shard suite takes as its last argument.
legs=$(printf '%s\n' "${members[@]}" | grep -c '_shard_[0-9]*$' || true)
for member in "${members[@]}"; do
  name=${member#//packages/dispatch:}
  suite=$(jq -r --arg name "$name" '.[$name] // empty' "$suites" 2>/dev/null) || suite=
  if [ -z "$suite" ]; then
    check "$member has its suite in packages/dispatch/BUILD.bazel's _E2E_BROWSER_SUITES" false
    continue
  fi
  case $suite in
    dispatch-browser-shard-suite.sh | dispatch-browser-alone-suite.sh | dispatch-browser-package-suite.sh | \
      dispatch-browser-multiprocess-suite.sh | dispatch-browser-visual-suite.sh) ;;
    *)
      check "$member runs one of the five suites that compare rows, not $suite" false
      continue
      ;;
  esac
  if [ ! -f "$script_dir/$suite" ]; then
    check "$member's suite $suite is beside this harness" false
    continue
  fi
  for reported in 3 2; do
    root=$(class_checkout "class-$name-$reported")
    case $suite in
      dispatch-browser-shard-suite.sh)
        leg=${name#e2e_}
        lane=${leg%_shard_*}
        args=("${leg##*_shard_}" "${lane//_/-}" 1012 "$legs")
        ;;
      dispatch-browser-alone-suite.sh)
        project=${name#e2e_}
        args=("${project//_/-}" 1012)
        ;;
      dispatch-browser-package-suite.sh)
        leg=${name#e2e_}
        args=("${leg//_/-}")
        ;;
      dispatch-browser-multiprocess-suite.sh) args=("$root/previous") ;;
      dispatch-browser-visual-suite.sh) args=(1012) ;;
    esac
    class_run "$root" "$reported" "$suite" "${args[@]}"
    if [ "$reported" = 3 ]; then
      check "$member: $suite passes a leg report that holds each of the 3 rows its leg selects" "$(is "$status" 0)"
    else
      check "$member: $suite fails a leg report that omits one of the 3 rows its leg selects" "$([ "$status" -ne 0 ] && echo true || echo false)"
    fi
  done
done

summary "dispatch-browser-target.sh, the browser suites' reporters and row checks, and the row comparison of every browser target"
