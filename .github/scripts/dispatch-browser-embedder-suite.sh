#!/usr/bin/env bash
# The embedder leg of the Dispatch browser suite: "the bar's two tiers against a counting
# embedder", package.json's e2e:embedder:run, each stack's Postgres a `docker run` of
# DISPATCH_E2E_PG_IMAGE, and the row check of its run.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-embedder-suite.sh
#
# The target //packages/dispatch:e2e_embedder runs it on the runner, through
# .github/scripts/dispatch-browser-target.sh, which placed the binaries, the dashboard and the
# contracts' dist in the checkout, from packages/dispatch. The run writes its JSON report where
# dispatch-browser-target.sh names it (PLAYWRIGHT_JSON_OUTPUT_FILE) and the traces of its failed
# rows under $TEST_UNDECLARED_OUTPUTS_DIR/test-results, which Bazel keeps as test.outputs/.
#
# After the run it holds the rows the list reporter gave a final result to the count that
# `--list` prints for the leg's selection (dispatch-browser-list-rows.sh), and fails where they
# differ, where the listing failed or where no row passed or was flaky; a failed run keeps its own
# status.
#
# Run from packages/dispatch under bazel test, through dispatch-browser-target.sh:
#   bazel test --config=ci <the flags of .github/ci/configurations.json's browser-embedder> \
#     //packages/dispatch:e2e_embedder
set -euo pipefail

[ "$#" -eq 0 ] || {
  echo "::error::dispatch-browser-embedder-suite.sh takes no argument. It was given: $*" >&2
  exit 2
}
root=$(cd "$(dirname "$0")/../.." && pwd)
out=$TEST_UNDECLARED_OUTPUTS_DIR

# The leg's selection, declared here and nowhere else: package.json's e2e:embedder:run, which
# holds its environment, its configuration, its project and its file filter. The run and its
# `--list` below both take it, so a filter added to the run's command alone leaves rows that the
# listing counts and the run does not report, and the row check fails it.
selection=(bun run e2e:embedder:run --)
# The run's output goes to the log as before and to a file the row check reads; its status is
# carried in a file, for the reason dispatch-browser-shard-suite.sh gives.
rm -f "$TEST_TMPDIR/suite-status"
{ "${selection[@]}" --reporter=list,json,./e2e/failure-reporter.ts,./e2e/shard-reporter.ts \
    --output "$out/test-results" 2>&1 || echo "$?" > "$TEST_TMPDIR/suite-status"; } |
  tee "$TEST_TMPDIR/playwright-log.txt"
status=0
[ ! -f "$TEST_TMPDIR/suite-status" ] || status=$(cat "$TEST_TMPDIR/suite-status")
# The listing's own status goes to the row check, which fails a listing that failed whatever it
# printed first.
listed=0
"${selection[@]}" --list --reporter=list > "$TEST_TMPDIR/playwright-list.txt" || listed=$?
rows_status=0
"$root/.github/scripts/dispatch-browser-list-rows.sh" embedder "$TEST_TMPDIR/playwright-log.txt" \
  "$TEST_TMPDIR/playwright-list.txt" "$listed" || rows_status=$?
# A failed run ends the leg on its own status, so the row check never turns it green; a run that
# passed ends it on the row check's.
[ "$status" -ne 0 ] || status=$rows_status
exit "$status"
