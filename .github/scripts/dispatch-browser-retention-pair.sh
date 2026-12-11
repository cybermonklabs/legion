#!/usr/bin/env bash
# Find the retention pair the multiprocess job's roll rows need
# (.github/ci-notes/dispatch-browser.md#retention-pair): packages/dispatch's
# e2e/tools/retention-pair.ts compares this tree's web/dist with the previous build's web/ under
# $RUNNER_TEMP/dispatch-previous, writes the pair's build under $RUNNER_TEMP/dispatch-retention,
# and prints the build's path as its last line, which becomes the calling step's output `build`.
# The tool's whole output stays in the log and in $RUNNER_TEMP/retention-pair.txt, and its exit
# status is the step's.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../packages/dispatch"
report="$RUNNER_TEMP/retention-pair.txt"
set +e
bun e2e/tools/retention-pair.ts --a web/dist --b "$RUNNER_TEMP/dispatch-previous/web" \
  --out "$RUNNER_TEMP/dispatch-retention" | tee "$report"
status=${PIPESTATUS[0]}
set -e
[[ "$status" -eq 0 ]] || exit "$status"
echo "build=$(tail -n 1 "$report")" >> "$GITHUB_OUTPUT"
