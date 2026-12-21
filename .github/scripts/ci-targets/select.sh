#!/usr/bin/env bash
# The targets job's selection (.github/workflows/ci.yaml, "Select each leg's tests from the
# graph"): on a pull request the targets bazel-diff finds the change reaches, then the files the
# workflow executes, then targets.py's selection for the route in $RUNNER_TEMP/route and the job
# CI_JOB names. targets.py reads CI_DAILY_PAIR, CI_LEG_FRESH and CI_NAMED_OPT_IN from the
# environment.
set -euo pipefail
route=$(cat "$RUNNER_TEMP/route")
impacted=()
if [ "$route" = pull_request ]; then
  base=$(cat "$RUNNER_TEMP/ci-targets/base.txt")
  .github/scripts/ci-targets/impacted.sh "$base" "$RUNNER_TEMP/ci-targets/impacted.txt"
  impacted=(--impacted "$RUNNER_TEMP/ci-targets/impacted.txt" --base "$base")
fi
bazel run //tools/bazelci/cmd/ci-executed -- --workspace "$GITHUB_WORKSPACE" > "$RUNNER_TEMP/ci-targets/ci-executed.json"
.github/scripts/ci-targets/targets.py select --route "$route" --job "$CI_JOB" --execution "$RUNNER_TEMP/ci-targets/ci-executed.json" "${impacted[@]}" --out "$RUNNER_TEMP/ci-targets"
