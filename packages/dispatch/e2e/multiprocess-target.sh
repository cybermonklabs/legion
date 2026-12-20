#!/usr/bin/env bash
# The two-process browser targets of packages/dispatch/BUILD.bazel that run in a test-browser leg:
# //packages/dispatch:e2e_verified_github and //packages/dispatch:e2e_multiprocess_witness. Each
# runs its rows in Chromium with one worker against two Dispatch processes, and leaves in its
# undeclared outputs what ci-ok's browser row reader owes its `e2e-project` identity
# (e2e/tools/dispatch-browser-target-rows.ts) and what Bazel's cache upload reads
# (tools/bazelci/cmd/bazel-cache/playwright.go).
#
#   e2e/multiprocess-target.sh <verified-github|multiprocess-witness>
#
#   verified-github       UI and ACCOUNT in the two-process OIDC profile, then CACHE in the same
#                         profile with DISPATCH_E2E_GITHUB_EVENTS=1 (e2e/README.md, "The verified
#                         GitHub profile"). Each run lists its rows with --list first, so a row a
#                         selection drops is seen rather than missing. CACHE runs whether UI and
#                         ACCOUNT passed or not, and the target fails if either run failed.
#   multiprocess-witness  the two-process witness file's rows outside witness mode
#                         (e2e/concurrent-witness.multiprocess.e2e.ts), through the package's
#                         e2e:multiprocess:run with DISPATCH_E2E_TWO_PROCESS_WITNESS=1.
#
# Run from packages/dispatch, as the target runs it (bazel/sh/checkout.sh --in packages/dispatch),
# after .github/scripts/dispatch-browser-built-inputs.sh has exported the web dist, the Go programs
# and DISPATCH_E2E_PG_CONNECTIONS from the target's runfiles. Its other inputs are the browser
# container's (.github/workflows/ci.yaml's test-browser legs, and the nightly's jobs of
# .github/workflows/dispatch-browser.yaml): Chromium at PLAYWRIGHT_BROWSERS_PATH and PostgreSQL
# 18 with its extensions at /usr/lib/postgresql/18/bin, which `runtime-inputs browser <lane>`
# keys with the image, its options, the leg's tools and the contracts bundle the leg built.
#
# It writes, under $TEST_UNDECLARED_OUTPUTS_DIR:
#   blob-report/report-alone-<identity>.zip  every run's rows in one blob report, merged by
#                                            Playwright's merge-reports
#   rows/alone-<identity>.txt                the rows the runs started, summed from each run's
#                                            `Running N tests` line
#   playwright-report.json                   the same merged rows as Playwright's JSON report,
#                                            retries and attachments included
#   test-results/<run>/                      each run's traces and screenshots (--output)
#   dispatch-e2e-record/                     the stacks' logs (.github/scripts/dispatch-browser-alone-record.sh)
#
# No per-run identity enters the action: a result the cache serves is the result of the run that
# executed it. The module-timing preload marks its evidence `action` provenance, with the five CI
# identity fields null, and e2e/tools/module-timing-records.ts stamps the identity of the run that
# reads a log (--served-by) outside the action.
set -euo pipefail

usage() {
  echo "e2e/multiprocess-target.sh: usage: e2e/multiprocess-target.sh <verified-github|multiprocess-witness>; given: $*" >&2
  exit 2
}

[ "$#" -eq 1 ] || usage "$@"
identity=$1
case $identity in
  verified-github | multiprocess-witness) ;;
  *) usage "$@" ;;
esac
: "${DISPATCH_E2E_PG_CONNECTIONS:?run the target command, which starts with dispatch-browser-built-inputs.sh}"
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:?the target writes its report under TEST_UNDECLARED_OUTPUTS_DIR, which Bazel sets}
[ -d "${PLAYWRIGHT_BROWSERS_PATH:-}" ] || {
  echo "e2e/multiprocess-target.sh: PLAYWRIGHT_BROWSERS_PATH names no directory ('${PLAYWRIGHT_BROWSERS_PATH:-}'): the target runs in the browser container, which holds its Chromium there" >&2
  exit 1
}
postgres=/usr/lib/postgresql/18/bin
[ -x "$postgres/initdb" ] && [ -x "$postgres/pg_ctl" ] || {
  echo "e2e/multiprocess-target.sh: no PostgreSQL server at $postgres: the target runs in the browser container, which holds PostgreSQL 18 there" >&2
  exit 1
}

root=$(cd ../.. && pwd -P)
target="e2e_${identity//-/_}"
# A short directory of the target's own under /tmp, not $TEST_TMPDIR: each stack's Postgres serves
# on a unix socket in the run directory, whose path holds at most 107 bytes
# (e2e/harness-postgres.ts's socketPathLimit), as .github/scripts/dispatch-browser-alone-suite.sh
# says.
work=$(mktemp -d /tmp/dispatch-e2e.XXXXXX)
trap 'rm -rf -- "$work"' EXIT
export TMPDIR=$work
export DISPATCH_E2E_PG_BIN=$postgres
export DISPATCH_E2E_PROCESSES=2
export DISPATCH_E2E_MODULE_TIMING_PROVENANCE=action
unset DATABASE_URL DISPATCH_E2E_PG_IMAGE GITHUB_RUN_ID GITHUB_RUN_ATTEMPT GITHUB_JOB RUNNER_NAME GITHUB_SHA
mkdir -p "$outputs/blob-report" "$outputs/rows" "$outputs/test-results" "$work/blobs"

status=0
runs=()
# list <name> <command>...: Playwright's listing of a run's rows (the command with --list), which
# fails the target where the config refuses the selection.
list() {
  local name=$1
  shift
  echo "e2e/multiprocess-target.sh: $target: the rows of run $name"
  "$@" --list || {
    echo "e2e/multiprocess-target.sh: $target: listing run $name failed" >&2
    status=1
    return 1
  }
}
# run <name> <command>...: one Playwright run, its blob report under $work/blobs/<name> (the blob
# reporter empties its directory when it starts, so each run has its own), its traces under
# test-results/<name>, and its log, for the row count, at $work/<name>.log. A failed run fails the
# target; the runs after it still run.
run() {
  local name=$1 run_status=0
  shift
  runs+=("$name")
  PLAYWRIGHT_BLOB_OUTPUT_DIR="$work/blobs/$name" PLAYWRIGHT_BLOB_OUTPUT_NAME="$name.zip" \
    "$@" --output "$outputs/test-results/$name" \
    --reporter=list,blob,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts 2>&1 |
    tee "$work/$name.log" || run_status=$?
  if [ "$run_status" -ne 0 ]; then
    echo "e2e/multiprocess-target.sh: $target: run $name exited $run_status" >&2
    status=1
  fi
}

playwright=(bun x playwright test --config e2e/playwright.config.ts --project=chromium --workers=1)
if [ "$identity" = verified-github ]; then
  ui=(e2e/github-line-snippets.e2e.ts e2e/github-account-link.multiprocess.e2e.ts)
  cache=(e2e/github-snippet-cache.multiprocess.e2e.ts)
  oidc=(env DISPATCH_E2E_SIGNIN=oidc)
  events=(env DISPATCH_E2E_SIGNIN=oidc DISPATCH_E2E_GITHUB_EVENTS=1)
  if list ui "${oidc[@]}" "${playwright[@]}" "${ui[@]}"; then
    run ui "${oidc[@]}" "${playwright[@]}" "${ui[@]}"
  fi
  if list cache "${events[@]}" "${playwright[@]}" "${cache[@]}"; then
    run cache "${events[@]}" "${playwright[@]}" "${cache[@]}"
  fi
else
  run witness env DISPATCH_E2E_TWO_PROCESS_WITNESS=1 \
    bun run e2e:multiprocess:run -- concurrent-witness.multiprocess
fi

# The stacks' own logs, kept beside the report whether the runs passed or not.
"$root/.github/scripts/dispatch-browser-alone-record.sh" "$work" ||
  echo "e2e/multiprocess-target.sh: $target: the record of what the runs left behind is incomplete" >&2
cp -R "$work/dispatch-e2e-record" "$outputs/" ||
  echo "e2e/multiprocess-target.sh: $target: could not keep the record beside the report" >&2

# One blob report and one JSON report of every run's rows: merge-reports reads each run's blob,
# attachments and retries included, and writes them again as one report of each kind.
if [ "${#runs[@]}" -gt 0 ]; then
  mkdir -p "$work/merge"
  for name in "${runs[@]}"; do
    [ ! -f "$work/blobs/$name/$name.zip" ] || cp "$work/blobs/$name/$name.zip" "$work/merge/"
  done
  if PLAYWRIGHT_BLOB_OUTPUT_DIR="$outputs/blob-report" PLAYWRIGHT_BLOB_OUTPUT_NAME="report-alone-$identity.zip" \
    PLAYWRIGHT_JSON_OUTPUT_NAME="$outputs/playwright-report.json" \
    bun x playwright merge-reports --reporter=blob,json "$work/merge" < /dev/null; then
    [ -s "$outputs/blob-report/report-alone-$identity.zip" ] && [ -s "$outputs/playwright-report.json" ] || {
      echo "e2e/multiprocess-target.sh: $target: merge-reports wrote no blob or JSON report" >&2
      status=1
    }
  else
    echo "e2e/multiprocess-target.sh: $target: merge-reports could not join the runs' blob reports" >&2
    status=1
  fi
fi

# The rows the runs started, summed from each run's own count; a run that printed none leaves no
# count, and ci-ok's reader names the file missing.
rows=0
counted=1
for name in "${runs[@]}"; do
  count=$(sed -n 's/^Running \([0-9][0-9]*\) tests\? using .*/\1/p' "$work/$name.log" | tail -n 1)
  if [[ $count =~ ^[0-9]+$ ]]; then
    rows=$((rows + count))
  else
    echo "e2e/multiprocess-target.sh: $target: run $name printed no row count" >&2
    counted=0
    status=1
  fi
done
[ "${#runs[@]}" -gt 0 ] && [ "$counted" = 1 ] && printf '%s\n' "$rows" > "$outputs/rows/alone-$identity.txt"
exit "$status"
