#!/usr/bin/env bash
# Finds the build the two-builds rows roll their retention over: runs
# packages/dispatch/e2e/tools/retention-pair.ts on this tree's web/dist as A and the previous
# release's web dist ($RUNNER_TEMP/dispatch-previous/web) as B, with any build it makes under
# $RUNNER_TEMP/dispatch-retention. The tool's report goes to the step's log and to
# $RUNNER_TEMP/retention-pair.txt, and its last line, a build's directory or an empty line, goes to
# the step's output as build=<line>, which the two-builds step passes as
# DISPATCH_E2E_RETENTION_BUILD. A walk the tool cannot finish exits non-zero, and so does this
# script, with the tool's status.
#
# Who runs it: the step "Find the retention pair the roll rows need" of the multiprocess job of
# .github/workflows/dispatch-browser.yaml; .github/ci-notes/dispatch-browser.md#retention-pair says
# what the pair is and why the step stands where it does.
#
# Run from the repository root, with $RUNNER_TEMP and $GITHUB_OUTPUT set:
#   .github/scripts/dispatch-browser-retention-pair.sh
set -euo pipefail

cd packages/dispatch
report="$RUNNER_TEMP/retention-pair.txt"
set +e
bun e2e/tools/retention-pair.ts --a web/dist --b "$RUNNER_TEMP/dispatch-previous/web" \
  --out "$RUNNER_TEMP/dispatch-retention" | tee "$report"
status=${PIPESTATUS[0]}
set -e
[[ "$status" -eq 0 ]] || exit "$status"
echo "build=$(tail -n 1 "$report")" >> "$GITHUB_OUTPUT"
