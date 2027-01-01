#!/usr/bin/env bash
set -euo pipefail
if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then
  source "$RUNNER_TEMP/main-comparison.sh"
else
  source "$GITHUB_WORKSPACE/.github/scripts/ci-comparison.sh"
fi
ci_comparison_close
if [[ ${LEGION_MAIN_COMPARISON:-} == true && "$LEGION_SELECT_OUTCOME" == success ]]; then
  ci_comparison_verify_bazel
  printf 'LEGION_SELECTION_COMPLETE=%s\n' "$TESTED_SHA" >> "$GITHUB_ENV"
fi
