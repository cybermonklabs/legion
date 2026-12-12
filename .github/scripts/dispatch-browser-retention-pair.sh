#!/usr/bin/env bash
# Finds the release the two-process job's retention rows run against, and hands its directory to
# the job's later steps.
#
# Who runs it: the step "Find the retention pair the roll rows need" of the multiprocess job of
# .github/workflows/dispatch-browser.yaml, from packages/dispatch, after the job built the previous
# release into $RUNNER_TEMP/dispatch-previous and placed this tree's web/dist. It takes no argument.
# It runs e2e/tools/retention-pair.ts with this tree's web/dist as A and the previous release's
# `web/` as B, builds any release it needs into $RUNNER_TEMP/dispatch-retention, prints the tool's
# report and keeps it in $RUNNER_TEMP/retention-pair.txt, and fails with the tool's own status.
# On success it writes the report's last line, that build's directory or an empty line where the
# pair needs none, as the step's output `build` (.github/ci-notes/dispatch-browser.md#retention-pair).
#
# It is a script so that the workflow file stays under the byte limit
# .github/scripts/check-workflow-files.sh holds it to (.github/ci-notes/README.md).
#
# Run from packages/dispatch: ../../.github/scripts/dispatch-browser-retention-pair.sh
set -euo pipefail

report="$RUNNER_TEMP/retention-pair.txt"
set +e
bun e2e/tools/retention-pair.ts --a web/dist --b "$RUNNER_TEMP/dispatch-previous/web" \
  --out "$RUNNER_TEMP/dispatch-retention" | tee "$report"
status=${PIPESTATUS[0]}
set -e
[[ "$status" -eq 0 ]] || exit "$status"
echo "build=$(tail -n 1 "$report")" >> "$GITHUB_OUTPUT"
