#!/usr/bin/env bash
# ci.yaml's targets job, step "Select each leg's tests from the graph": on a pull request, the
# targets the change reaches (impacted.sh, from the run's base in base.txt); the test-times table
# the legs are packed by (.github/scripts/test-times-latest.sh: the daily refresh's newest table,
# else the committed one, which stays where the script itself fails); what a run of ci.yaml
# executes (ci-executed); and the selection, written by targets.py select into
# $RUNNER_TEMP/ci-targets with the step's outputs.
# why: .github/ci-notes/ci-job-targets.md#graph-selection-and-partitioning
#
# Its inputs, from the step's env: CI_JOB (the named route's job), GH_TOKEN (the job's token, with
# actions read, for the table's download), RUNNER_TEMP, GITHUB_WORKSPACE and GITHUB_OUTPUT, and
# $RUNNER_TEMP/route and $RUNNER_TEMP/ci-targets/base.txt from the steps before. Run from the
# checkout's root.
set -euo pipefail

route=$(cat "$RUNNER_TEMP/route")
impacted=()
if [ "$route" = pull_request ]; then
  base=$(cat "$RUNNER_TEMP/ci-targets/base.txt")
  .github/scripts/ci-targets/impacted.sh "$base" "$RUNNER_TEMP/ci-targets/impacted.txt"
  impacted=(--impacted "$RUNNER_TEMP/ci-targets/impacted.txt" --base "$base")
fi
TEST_TIMES=$(.github/scripts/test-times-latest.sh "$RUNNER_TEMP/test-times") || TEST_TIMES=
export TEST_TIMES
bazel run //tools/bazelci/cmd/ci-executed -- --workspace "$GITHUB_WORKSPACE" > "$RUNNER_TEMP/ci-targets/ci-executed.json"
.github/scripts/ci-targets/targets.py select --route "$route" --job "$CI_JOB" \
  --execution "$RUNNER_TEMP/ci-targets/ci-executed.json" "${impacted[@]}" --out "$RUNNER_TEMP/ci-targets"
