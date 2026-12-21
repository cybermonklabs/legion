#!/usr/bin/env bash
set -euo pipefail

out=$RUNNER_TEMP/ci-targets
route=$(cat "$RUNNER_TEMP/route")
impacted=()
if [ "$route" = pull_request ]; then
  base=$(cat "$out/base.txt")
  .github/scripts/ci-targets/impacted.sh "$base" "$out/impacted.txt"
  impacted=(--impacted "$out/impacted.txt" --base "$base")
fi
bazel run //tools/bazelci/cmd/ci-executed -- --workspace "$GITHUB_WORKSPACE" > "$out/ci-executed.json"
times=()
# Keep the fetched table with the selection artifact so leg assignments can be reproduced.
.github/scripts/ci-targets/live-times.sh fetch "$out/live-times.json"
if [ -s "$out/live-times.json" ]; then
  times=(--times "$out/live-times.json")
fi
exec .github/scripts/ci-targets/targets.py select --route "$route" --job "${CI_JOB:-}" --execution "$out/ci-executed.json" \
  "${impacted[@]}" "${times[@]}" --out "$out"
