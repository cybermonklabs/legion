#!/usr/bin/env bash
# select.sh: the targets job's step "Select each leg's tests from the graph" (ci.yaml). On a pull
# request it lists the targets the change impacts against the base (impacted.sh); it writes the
# shared Go closure's inputs (ci-executed); it fetches the live test times (live-times.sh fetch,
# kept in the run's ci-targets artifact beside the selection that read them); and it runs
# targets.py select over all three, into $RUNNER_TEMP/ci-targets.
#
# Env: $RUNNER_TEMP/route (the route ci-route.sh wrote), CI_JOB and CI_LEG_FRESH (the dispatch's
# inputs), GH_TOKEN and GITHUB_REPOSITORY (live-times.sh), and GITHUB_WORKSPACE. A group-route
# push (GITHUB_EVENT_NAME) with DISPATCH_STAGING_MEMBERS=true passes base.txt as --base for its
# selection snapshot.
set -euo pipefail

out=$RUNNER_TEMP/ci-targets
route=$(cat "$RUNNER_TEMP/route")
impacted=()
if [ "$route" = pull_request ]; then
  base=$(cat "$out/base.txt")
  .github/scripts/ci-targets/impacted.sh "$base" "$out/impacted.txt"
  impacted=(--impacted "$out/impacted.txt" --base "$base")
elif [ "$route" = group ] && [ "$GITHUB_EVENT_NAME" = push ] && [ "${DISPATCH_STAGING_MEMBERS:-}" = true ]; then
  impacted=(--base "$(cat "$out/base.txt")")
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
