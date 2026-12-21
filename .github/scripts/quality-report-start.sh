#!/usr/bin/env bash
set -euo pipefail

if [ "$QUALITY_REPORT" = off ]; then echo "The repository variable QUALITY_REPORT is off: no report"; exit 0; fi
go -C tools/quality/cmd/quality build .
git worktree add --detach "$RUNNER_TEMP/quality-head" HEAD
BASE=$(cat "$RUNNER_TEMP/base.txt")
export BASE
# shellcheck disable=SC2016 # the pooled bash -c expands these, not this step's shell
HARNESS_POOL_DIR="$RUNNER_TEMP/harness-pool/quality" exec .github/scripts/harness-pool.sh start --minutes 15 quality-report bash -c 'tools/quality/cmd/quality/quality report --repo "$RUNNER_TEMP/quality-head" --base "$BASE" --out "$RUNNER_TEMP/quality" --summary "$GITHUB_STEP_SUMMARY" --job-timeout "${JOB_TIMEOUT_MINUTES}m"'
