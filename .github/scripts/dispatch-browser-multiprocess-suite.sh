#!/usr/bin/env bash
# The multiprocess leg of the Dispatch browser suite: three Playwright runs against two server
# processes, each stack's Postgres a `docker run` of the image DISPATCH_E2E_PG_IMAGE names
# (e2e/harness-postgres.ts), and the one JSON report of the three.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-multiprocess-suite.sh <previous build>
#
# The target //packages/dispatch:e2e_multiprocess runs it on the runner, through
# .github/scripts/dispatch-browser-target.sh, which placed the binaries, the dashboard and the
# contracts' dist in the checkout, from packages/dispatch. <previous build> is the directory of
# //packages/envoy/scripts:dispatch_previous_build, which the target holds, so a new pin runs it
# again.
#
# The runs, one after another, stopping at the first that fails:
#   - the two-builds rows, B serving the previous release's dashboard (its web/) and both
#     processes this tree's server; where that pair lacks a witness either way, the rows walk the
#     release tags for a retention pair (e2e/tools/retention-pair.ts), so the leg first fetches
#     main's history and those tags into the checkout;
#   - the dashboard rows, both processes serving this tree's dashboard, with the disk stall the
#     stall row reads (DISPATCH_E2E_PG_STALL_DIR, under the test's own directory);
#   - the sign-in across the two processes.
# Each run writes a blob report of its own under the test's directory, and playwright-report.json
# is their merge, the one report the cache's upload reads for the target (a JSON reporter of each
# run would write that one file over the run before). The traces of a failed row go under
# $TEST_UNDECLARED_OUTPUTS_DIR/test-results/<run>, which Bazel keeps.
#
# Run from packages/dispatch under bazel test, through dispatch-browser-target.sh:
#   bazel test --config=ci <the flags of .github/ci/configurations.json's browser-multiprocess> \
#     //packages/dispatch:e2e_multiprocess
set -euo pipefail

[ "$#" -eq 1 ] || {
  echo "::error::dispatch-browser-multiprocess-suite.sh takes the previous release's build:" \
    ".github/scripts/dispatch-browser-multiprocess-suite.sh <previous build>. It was given: $*" >&2
  exit 2
}
previous=$1
root=$(cd "$(dirname "$0")/../.." && pwd)
out=$TEST_UNDECLARED_OUTPUTS_DIR

(cd "$root" && .github/scripts/fetch-main-history.sh)

blobs=$TEST_TMPDIR/blob-report
reporters=--reporter=list,blob,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts
export PLAYWRIGHT_BLOB_OUTPUT_DIR=$blobs
status=0
PLAYWRIGHT_BLOB_OUTPUT_NAME=two-builds.zip DISPATCH_E2E_WEB_DIST_B="$previous/web" \
  bun run e2e:multiprocess:run -- "$reporters" --output "$out/test-results/two-builds" two-builds.multiprocess ||
  status=$?
if [ "$status" -eq 0 ]; then
  PLAYWRIGHT_BLOB_OUTPUT_NAME=dashboard.zip DISPATCH_E2E_PG_STALL_DIR="$TEST_TMPDIR/pg-stall" \
    bun run e2e:multiprocess:run -- "$reporters" --output "$out/test-results/dashboard" ||
    status=$?
fi
if [ "$status" -eq 0 ]; then
  PLAYWRIGHT_BLOB_OUTPUT_NAME=sign-in.zip DISPATCH_E2E_PG_STALL_DIR="$TEST_TMPDIR/pg-stall" \
    DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_SIGNIN=oidc \
    bun x playwright test --config e2e/playwright.config.ts "$reporters" --output "$out/test-results/sign-in" ||
    status=$?
fi
# merge-reports exits 1 on a report that holds a failed row as on one it could not write, so the
# file is what says the merge ran; the runs' own status above is the leg's. Both run Playwright
# through the target's own Bun (`bun x`), since the target holds no bunx.
bun x playwright merge-reports --reporter=json "$blobs" > /dev/null || true
if [ ! -f "$PLAYWRIGHT_JSON_OUTPUT_FILE" ]; then
  echo "::error::playwright merge-reports wrote no $PLAYWRIGHT_JSON_OUTPUT_FILE from $blobs" >&2
  [ "$status" -ne 0 ] || status=1
fi
exit "$status"
