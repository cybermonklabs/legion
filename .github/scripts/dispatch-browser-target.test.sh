#!/usr/bin/env bash
# Tests for .github/scripts/dispatch-browser-target.sh, what every Dispatch browser target runs
# before its leg, for the reporters .github/scripts/dispatch-browser-shard-suite.sh runs, and the
# class case: every browser target that configurations.json names makes the row comparison of its
# kind.
#
# Each case copies the script under test into a miniature checkout under a temporary directory,
# with stand-in binaries, a stand-in dashboard and a stand-in bun, bunx and weed first on PATH, and
# runs it as a target runs it under bazel test, with TEST_TMPDIR and TEST_UNDECLARED_OUTPUTS_DIR
# set. The shard suite's case holds the json reporter to its place in the reporter list and the
# JSON report to the file Bazel keeps as test.outputs/playwright-report.json: the stand-in bunx
# writes the report where PLAYWRIGHT_JSON_OUTPUT_FILE names it only when `json` is a reporter it
# was given, as Playwright does.
#
# The class case's members are every //packages/dispatch:e2e_* pattern of each pattern set of
# .github/ci/configurations.json whose from starts with dispatch-browser/ or dispatch-browser-pr/,
# read from the file (the dispatch-two-builds/browser targets are outside the class, Decision 37).
# packages/dispatch/BUILD.bazel builds each browser target's suite from one dictionary, target name
# to suite script, which a genrule writes as packages/dispatch/e2e-browser-suites.json, one JSON
# object: {"e2e_full_shard_1": "dispatch-browser-shard-suite.sh", ...}. For each member the case
# fails, naming it, where that file has no suite for it, where its suite is none of the five that
# compare rows (the shard and alone suites a blob report's rows against the count the run printed,
# the embedder, multiprocess and visual suites the rows the list reporter gave a final result
# against the `--list` of their selection), or where its suite, run here as its target runs it
# under stand-ins, does not pass a leg report that holds each of the three rows its leg selects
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

echo "case: the shard leg runs the json reporter into the file Bazel keeps"
root=$(checkout shard)
outputs="$root/test/outputs"
# The leg's own neighbours, each a stand-in: the store's wait and check, the sampler and the record.
printf '#!/bin/sh\nexit 0\n' > "$root/.github/scripts/dispatch-browser-wait-for-store.sh"
printf '#!/bin/sh\n[ "$1" != sample ] || exec sleep 300\n' > "$root/.github/scripts/dispatch-browser-samples.sh"
printf '#!/bin/sh\nmkdir -p "$RUNNER_TEMP/dispatch-e2e-record"\n' > "$root/.github/scripts/dispatch-browser-shard-record.sh"
printf '#!/bin/sh\nexit 0\n' > "$root/packages/envoy/internal/tests3/one-collection.sh"
printf '#!/bin/sh\nexec sleep 300\n' > "$root/bin/weed"
cat > "$root/bin/bunx" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$STAND_IN_ARGS"
echo "blob=$PLAYWRIGHT_BLOB_OUTPUT_DIR/$PLAYWRIGHT_BLOB_OUTPUT_NAME" >> "$STAND_IN_ARGS"
for argument in "$@"; do
  case $argument in
    --reporter=*) [[ ,${argument#--reporter=}, == *,json,* ]] && echo '{"suites": []}' > "$PLAYWRIGHT_JSON_OUTPUT_FILE" ;;
  esac
done
echo "Running 3 tests using 4 workers, shard 1 of 6"
SH
chmod +x "$root"/.github/scripts/*.sh "$root/packages/envoy/internal/tests3/one-collection.sh" "$root/bin/weed" "$root/bin/bunx"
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

# class_checkout <name>: a checkout as `checkout` makes it, holding every dispatch-browser-*.sh
# beside this harness and e2e/visual-run.sh, with a stand-in for each of a leg's neighbours (the
# store's wait, the sampler, the two records, the history fetch, the collection check, weed) and a
# stand-in Playwright, which bunx runs, `bun run <script> --` runs as package.json's script would,
# and docker runs as e2e/visual-run.sh's container would. The leg selects three rows, and a run
# reports $STAND_IN_REPORTED of them: it prints the selection's count as Playwright's `Running N
# tests` line, the rows it ran as the list reporter's lines and its summary, writes the JSON
# report where Playwright would when `json` is a reporter, a blob report whose text is its row
# count when `blob` is one, and for a sharded run the shard reporter's two row lists where
# DISPATCH_E2E_LEG_ROWS_DIR names a directory. A `--list` prints the three rows and `Total: 3
# tests in 1 file`, and a `merge-reports` writes the rows of the blob reports it is given as a JSON
# report's stats, where the json reporter would. Prints the checkout's root.
class_checkout() {
  local root suite
  root=$(checkout "$1")
  for suite in "$script_dir"/dispatch-browser-*.sh; do
    case $suite in
      *.test.sh) ;;
      *) cp "$suite" "$root/.github/scripts/" ;;
    esac
  done
  cp "$repo_root/packages/dispatch/e2e/visual-run.sh" "$root/packages/dispatch/e2e/"
  printf '#!/bin/sh\nexit 0\n' > "$root/.github/scripts/dispatch-browser-wait-for-store.sh"
  printf '#!/bin/sh\n[ "$1" != sample ] || exec sleep 300\n' > "$root/.github/scripts/dispatch-browser-samples.sh"
  for record in shard alone; do
    printf '#!/bin/sh\nmkdir -p "$RUNNER_TEMP/dispatch-e2e-record"\n' > "$root/.github/scripts/dispatch-browser-$record-record.sh"
  done
  printf '#!/bin/sh\nexit 0\n' > "$root/.github/scripts/fetch-main-history.sh"
  printf '#!/bin/sh\nexit 0\n' > "$root/packages/envoy/internal/tests3/one-collection.sh"
  printf '#!/bin/sh\nexec sleep 300\n' > "$root/bin/weed"
  mkdir -p "$root/previous/web"
  cat > "$root/bin/playwright-stand-in" <<'SH'
#!/usr/bin/env bash
selected=3
reported=${STAND_IN_REPORTED:?}
rows() { for row in $(seq "$1"); do printf '["chromium","e2e/rows.e2e.ts","row %s"]\n' "$row"; done; }
case " $* " in
  *" merge-reports "*)
    blobs=${*: -1}
    count=0
    for blob in "$blobs"/*.zip; do
      [ ! -f "$blob" ] || count=$((count + $(cat "$blob")))
    done
    report="{\"stats\": {\"expected\": $count, \"unexpected\": 0, \"flaky\": 0, \"skipped\": 0}}"
    if [ -n "${PLAYWRIGHT_JSON_OUTPUT_FILE:-}" ]; then
      echo "$report" > "$PLAYWRIGHT_JSON_OUTPUT_FILE"
    elif [ -n "${PLAYWRIGHT_JSON_OUTPUT_NAME:-}" ]; then
      echo "$report" > "$PLAYWRIGHT_JSON_OUTPUT_NAME"
    else
      echo "$report"
    fi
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
        echo "$reported" > "$PLAYWRIGHT_BLOB_OUTPUT_DIR/${PLAYWRIGHT_BLOB_OUTPUT_NAME:-report.zip}"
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
  cat > "$root/bin/bunx" <<'SH'
#!/usr/bin/env bash
[ "$1" != playwright ] || shift
exec "$(dirname "$0")/playwright-stand-in" "$@"
SH
  cat > "$root/bin/bun" <<'SH'
#!/usr/bin/env bash
case $1 in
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
  chmod +x "$root"/.github/scripts/*.sh "$root/packages/dispatch/e2e/visual-run.sh" \
    "$root/packages/envoy/internal/tests3/one-collection.sh" "$root"/bin/*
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
      TEST_TMPDIR="$root/test/tmp" TEST_UNDECLARED_OUTPUTS_DIR="$root/test/outputs" TMPDIR="$root/test/tmp" \
      PLAYWRIGHT_JSON_OUTPUT_FILE="$root/test/outputs/playwright-report.json" DISPATCH_E2E_PG_CONNECTIONS=1012 \
      "$root/.github/scripts/$suite" "$@" 2>&1)
  status=$?
  set -e
}

echo "case: every browser target that configurations.json names makes the row comparison of its kind"
configurations="$repo_root/.github/ci/configurations.json"
suites="$repo_root/packages/dispatch/e2e-browser-suites.json"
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
    check "$member has its suite in packages/dispatch/e2e-browser-suites.json" false
    continue
  fi
  case $suite in
    dispatch-browser-shard-suite.sh | dispatch-browser-alone-suite.sh | dispatch-browser-embedder-suite.sh | \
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
      dispatch-browser-multiprocess-suite.sh) args=("$root/previous") ;;
      dispatch-browser-visual-suite.sh) args=(1012) ;;
      *) args=() ;;
    esac
    class_run "$root" "$reported" "$suite" "${args[@]}"
    if [ "$reported" = 3 ]; then
      check "$member: $suite passes a leg report that holds each of the 3 rows its leg selects" "$(is "$status" 0)"
    else
      check "$member: $suite fails a leg report that omits one of the 3 rows its leg selects" "$([ "$status" -ne 0 ] && echo true || echo false)"
    fi
  done
done

summary "dispatch-browser-target.sh, the shard suite's reporters and the row comparison of every browser target"
