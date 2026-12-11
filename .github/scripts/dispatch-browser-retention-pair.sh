#!/usr/bin/env bash
# Find the retention build for the multiprocess roll rows from packages/dispatch.
# Keep the tool's report and exit status, and publish its final line as the build output.
# why: .github/ci-notes/dispatch-browser.md#retention-pair
set -euo pipefail

report="$RUNNER_TEMP/retention-pair.txt"
set +e
bun e2e/tools/retention-pair.ts --a web/dist --b "$RUNNER_TEMP/dispatch-previous/web" \
  --out "$RUNNER_TEMP/dispatch-retention" | tee "$report"
status=${PIPESTATUS[0]}
set -e
[[ "$status" -eq 0 ]] || exit "$status"
echo "build=$(tail -n 1 "$report")" >> "$GITHUB_OUTPUT"
