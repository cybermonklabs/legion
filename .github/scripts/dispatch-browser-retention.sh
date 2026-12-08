#!/usr/bin/env bash
# Run in packages/dispatch, the step's working-directory. Keep the tool's output in the log and
# report file, preserve its pipeline status, and expose the final line as the step's build output.
# why: .github/ci-notes/dispatch-browser.md#how-the-two-process-job-finds-the-retention-pair
set -e

report="$RUNNER_TEMP/retention-pair.txt"
set +e
bun e2e/tools/retention-pair.ts --a web/dist --b "$RUNNER_TEMP/dispatch-previous/web" \
  --out "$RUNNER_TEMP/dispatch-retention" | tee "$report"
status=${PIPESTATUS[0]}
set -e
[[ "$status" -eq 0 ]] || exit "$status"
echo "build=$(tail -n 1 "$report")" >> "$GITHUB_OUTPUT"
