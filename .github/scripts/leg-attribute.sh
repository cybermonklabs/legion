#!/usr/bin/env bash
# The merge bot's evidence of a failed test leg of ci.yaml, which `ci-leg.sh attribute` runs after
# the leg's evidence upload and before its verdict.
#
# On the group route (a merge group, the train and the merge bot's runs), where the ordinary run
# exited other than 0 or a test summary of its BEP is not PASSED (FLAKY among them, as the verdict
# fails it), it runs `bazel run //tools/bazelci/cmd/failed-targets` over <legdir>/ordinary, which
# writes $RUNNER_TEMP/merge-bot/failed-targets.json: each failed target and every repository file
# it reads (`bazel query 'deps(...)'` with the leg's startup options, so the query reuses the run's
# server, and //bazel:repository_inputs, each workspace file a repository rule or a patch of
# MODULE.bazel reads), as packages/envoy/cievidence's FailedTargetsFile. It appends written=true to
# $GITHUB_OUTPUT when the file is written, so the next step uploads it as
# bazel-failed-<the job's check run id>.
#
# It writes nothing on another route, for a passing run, for a run that left no BEP (a leg that
# failed before its tests, which the bot reads by its failed step) or over a runtime.bazelrc the
# service step did not freeze. It always exits 0, so it never changes the leg's verdict: a writer's
# failure is a warning, and the bot reads a failure with no file as unexplained.
#
# Usage, from the checkout's root:
#   leg-attribute.sh <job> <leg> <route> <leg directory> <part file> <runtime.bazelrc> <its frozen SHA-256 file>
set -euo pipefail
trap 'exit 0' EXIT

if [ "$#" -ne 7 ]; then
  echo "::warning::leg-attribute: $# arguments, where it takes <job> <leg> <route> <leg directory> <part file> <runtime.bazelrc> <its frozen SHA-256 file>, so no failed-target file" >&2
  exit 0
fi
job=$1 leg=$2 route=$3 legdir=$4 part=$5 rc=$6 rc_record=$7
: "${RUNNER_TEMP:?RUNNER_TEMP must name the runner temporary directory}"
out=$RUNNER_TEMP/merge-bot/failed-targets.json bep=$legdir/ordinary/bep.json

if [ "$route" != group ]; then
  echo "ci-leg: $job leg $leg: the $route route, whose failures the merge bot reads no cause of, so no failed-target file"
  exit 0
fi
if [ ! -f "$bep" ]; then
  echo "ci-leg: $job leg $leg: the ordinary run left no BEP, so no failed-target file"
  exit 0
fi
status=missing
[ ! -f "$legdir/ordinary/status" ] || status=$(< "$legdir/ordinary/status")
if [ "$status" = 0 ] && jq -ne 'all(inputs; .testSummary == null or .testSummary.overallStatus == "PASSED")' "$bep" > /dev/null 2>&1; then
  echo "ci-leg: $job leg $leg: the ordinary run failed no target, so no failed-target file"
  exit 0
fi
recorded=missing actual=
[ ! -f "$rc_record" ] || recorded=$(< "$rc_record")
[ ! -f "$rc" ] || actual=$(sha256sum < "$rc")
if [ "${actual%% *}" != "$recorded" ]; then
  echo "::warning::ci-leg: $job leg $leg: $rc is not the file the service step froze, so no failed-target file" >&2
  exit 0
fi
mkdir -p "$RUNNER_TEMP/merge-bot"
if bazel --bazelrc="$rc" run --config=ci //tools/bazelci/cmd/failed-targets -- \
  --leg "$legdir" --part "$part" --out "$out" --startup-flag="--bazelrc=$rc" \
  --query-flag=--lockfile_mode=error --also=//bazel:repository_inputs && [ -f "$out" ]; then
  echo "written=true" >> "${GITHUB_OUTPUT:?leg-attribute writes its output to GITHUB_OUTPUT, which is unset}"
  exit 0
fi
echo "::warning::ci-leg: $job leg $leg: the failed-target writer wrote no file, so the merge bot reads this leg's failure as unexplained" >&2
