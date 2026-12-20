#!/usr/bin/env bash
set -eo pipefail

mkdir -p "$RUNNER_TEMP/quality"
jq -n --arg run_id "$GITHUB_RUN_ID" --arg run_attempt "$GITHUB_RUN_ATTEMPT" --arg head_sha "$HEAD_SHA" \
  '{run_id: $run_id, run_attempt: $run_attempt, head_sha: $head_sha}' > "$RUNNER_TEMP/quality/provenance.json"
