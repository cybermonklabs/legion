#!/usr/bin/env bash
# The plan step of ci.yaml's changes job: runs the planner (`bazel-shards plan`, the package doc of
# tools/bazelci/cmd/bazel-shards/main.go) over .github/ci/configurations.json for this run, and
# hands it the base and the registry mode the base step found and, on a workflow_dispatch, the
# mode, the job and a replacement's replaced plan that the request step wrote. The planner writes
# the plan to $RUNNER_TEMP/shard-plan.json, its label files beside it, and appends the run's
# scheduling outputs (the shard, browser and lint matrices, the six _planned start gates, the
# dispatch's mode and job, and a refusal) to $GITHUB_OUTPUT, which the changes job publishes.
#
# The planner requires a mode on a workflow_dispatch and refuses one on any other event, so this
# script passes --dispatch-mode, --requested-job and --replaces-plan only where the request step
# wrote them: .github/scripts/ci-request.sh writes a mode on every dispatch, ci-replacement.sh
# writes replacement, its unit and the replaced plan on a validated replacement, and the step does
# not run on a refused one. A workflow_dispatch that reaches this script with no mode is refused
# here, before Bazel runs, naming the request step. An audit run (the schedule, or a dispatch whose
# audit input is true) adds --config=audit to the planner's Bazel command and is planned by its mode
# as any other run: an audit dispatch of exactly refs/heads/main is mode all, and one of another ref
# is a request of the job it names, or refused.
#
# Its environment, each through the step's env: CI_BASE_SHA and REGISTRY_MODE, the base step's
# outputs; TWO_BUILDS_PREVIOUS; AUDIT, true or empty; DISPATCH_MODE, REQUESTED_JOB and
# REPLACES_PLAN, the request step's dispatch_mode, requested_job and replaces_plan, each empty
# where it wrote none; and the runner's GITHUB_EVENT_NAME, GITHUB_EVENT_PATH, GITHUB_OUTPUT,
# GITHUB_STEP_SUMMARY and RUNNER_TEMP. It exits with the planner's status.
#
# Run from the checkout's root, as the step runs it: .github/scripts/ci-plan.sh
# Its tests are in ci-plan.test.sh.
set -euo pipefail

if [ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && [ -z "${DISPATCH_MODE:-}" ]; then
  echo "::error::this workflow_dispatch reached the plan with no mode: the request step (.github/scripts/ci-request.sh) writes dispatch_mode on every dispatch it does not refuse, and the planner refuses a dispatch with none"
  exit 1
fi

# No OIDC request variable in this Bazel command's build events (setup-bazel's Go SDK step).
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
exec bazel run --config=ci ${AUDIT:+--config=audit} //tools/bazelci/cmd/bazel-shards -- plan \
  --configurations .github/ci/configurations.json --cold-seconds .github/ci/cold-seconds.tsv \
  --workflow .github/workflows/ci.yaml \
  --shards-x64 5 --shards-arm64 4 --event-name "$GITHUB_EVENT_NAME" --event-path "$GITHUB_EVENT_PATH" \
  --out "$RUNNER_TEMP/shard-plan.json" --summary "$GITHUB_STEP_SUMMARY" \
  --base "$CI_BASE_SHA" --registry-mode "$REGISTRY_MODE" --github-output "$GITHUB_OUTPUT" \
  ${TWO_BUILDS_PREVIOUS:+--two-builds-previous "$TWO_BUILDS_PREVIOUS"} \
  ${DISPATCH_MODE:+--dispatch-mode "$DISPATCH_MODE"} ${REQUESTED_JOB:+--requested-job "$REQUESTED_JOB"} \
  ${REPLACES_PLAN:+--replaces-plan "$REPLACES_PLAN"}
