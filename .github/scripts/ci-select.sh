#!/usr/bin/env bash
set -eo pipefail

route=$(cat "$RUNNER_TEMP/route")
impacted=()
if [ "$route" = pull_request ]; then
  base=$(cat "$RUNNER_TEMP/ci-targets/base.txt")
  .github/scripts/ci-targets/impacted.sh "$base" "$RUNNER_TEMP/ci-targets/impacted.txt"
  impacted=(--impacted "$RUNNER_TEMP/ci-targets/impacted.txt" --base "$base")
fi
bazel run //tools/bazelci/cmd/ci-executed -- --workspace "$GITHUB_WORKSPACE" > "$RUNNER_TEMP/ci-targets/ci-executed.json"
.github/scripts/ci-targets/targets.py select --route "$route" --job "$CI_JOB" --execution "$RUNNER_TEMP/ci-targets/ci-executed.json" "${impacted[@]}" --out "$RUNNER_TEMP/ci-targets"
