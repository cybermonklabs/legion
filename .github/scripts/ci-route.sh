#!/usr/bin/env bash
# ci-route: the one validator of a run of .github/workflows/ci.yaml. The first step of its
# `targets` job runs it, before any other work. It reads the event, the ref, the actor who started
# the run and the dispatch's inputs; it prints the run's route and refuses the runs no route
# admits. It decides nothing any other job reads: every job of ci.yaml reads the same event fields
# directly in its `if:`, and every work job needs `targets`, so a refusal here, which fails the step and
# with it `targets`, starts no work job whatever those conditions say. ci-route.test.sh holds the
# two in agreement: one case per route and per refusal, each run through this script and through
# every job's `if:` with .github/scripts/workflow_expressions.py.
#
# The routes, and what `targets` selects on each (.github/scripts/ci-targets/targets.py), every one
# without the targets tagged native-envoy-go, whose tests a retained native leg job runs:
#   pull_request  a pull_request event: the tests bazel-diff finds impacted against the base,
#                 without the targets tagged slow or merge-group-placement. Every job starts.
#   group         a merge_group event, a merge-bot staging push or tree-check dispatch, or a
#                 workflow_dispatch of a refs/heads/force-march/ ref that sjawhar or
#                 sjawhar-agent[bot] started (the train), first attempt or re-run: every required
#                 test, slow included, without the targets tagged merge-group-excluded; Bazel's
#                 test cache answers the tests the change did not touch. Every job starts.
#   full          a schedule event, or a workflow_dispatch of refs/heads/main naming neither a job
#                 nor two-builds-previous (the dispatch main-bypass-check.yaml makes): every test.
#                 Every job starts.
#   release       a workflow_dispatch off main naming two-builds-previous and no job (the dispatch
#                 release-envoy-listener.yaml makes): the targets tagged release-comparison, all
#                 of them x86_64, so `targets` and test-x86_64 start.
#   named         a workflow_dispatch naming one work job of ci.yaml: that job's whole class, slow
#                 included. `targets` and that job start.
# Refused, with an ::error:: naming why, and exit 1:
#   * an event ci.yaml does not run on;
#   * a push outside the merge bot's staging refs;
#   * a tree-check dispatch with an invalid intent, ref or migration-base, or with job or
#     two-builds-previous;
#   * a job no route starts (only the work jobs below can be named);
#   * two-builds-previous beside a job, on main, or on a train dispatch;
#   * a job on a train dispatch, which starts every job, so the job would select nothing;
#   * a refs/heads/force-march/ dispatch by any other actor that names no job;
#   * any other dispatch off main that names neither a job nor two-builds-previous.
#
# The ref and the actor are compared exactly, where GitHub's expressions ignore case: a dispatch of
# refs/heads/Main, or of refs/heads/Force-March/x, is refused here although a job's `if:` reads it
# as main or as the train. Such a run starts nothing, since every work job needs `targets`.
#
# Inputs, from the runner and from the step's env:
#   GITHUB_EVENT_NAME, GITHUB_REF, GITHUB_TRIGGERING_ACTOR   as Actions sets them;
#   CI_JOB                 the dispatch's `job` input, empty or unset elsewhere;
#   TWO_BUILDS_PREVIOUS    the dispatch's `two-builds-previous` input, empty or unset elsewhere;
#   MERGE_BOT_INTENT       the tree-check intent, empty or unset elsewhere;
#   MIGRATION_BASE         the dispatch's `migration-base` input, empty or unset elsewhere.
# Stdout holds the route and nothing else; the line that says why goes to stderr.
#
# Usage: .github/scripts/ci-route.sh
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/staging-ref.sh
source "$script_dir/staging-ref.sh"

# The jobs of ci.yaml a dispatch may name: the test jobs and the two retained native leg jobs.
WORK_JOBS=(test-arm64 test-x86_64 test-browser envoy-go-legs envoy-go-race-docs)
# The actors whose dispatch of a refs/heads/force-march/ ref is the train (the group route).
TRAIN_ACTORS=(sjawhar 'sjawhar-agent[bot]')
TRAIN_PREFIX=refs/heads/force-march/

event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
ref=${GITHUB_REF:?GITHUB_REF must name the ref the run is of}
actor=${GITHUB_TRIGGERING_ACTOR:-}
job=${CI_JOB:-}
previous=${TWO_BUILDS_PREVIOUS:-}
intent=${MERGE_BOT_INTENT:-}
migration_base=${MIGRATION_BASE:-}

refuse() {
  echo "::error::ci-route refuses this run, so no job of it starts: $*" >&2
  exit 1
}

route() {
  echo "ci-route: $1 ($2)" >&2
  echo "$1"
  exit 0
}

case $event in
  pull_request) route pull_request "a pull request" ;;
  merge_group) route group "a merge group" ;;
  schedule) route full "the daily run" ;;
  push)
    [[ $ref =~ $STAGING_REF_RE ]] ||
      refuse "a push of $ref is no staging ref of the merge bot (refs/heads/automation/merge-bot/<UUIDv7>/<n>)"
    route group "a staging push of the merge bot, $ref"
    ;;
  workflow_dispatch) ;;
  *) refuse "ci.yaml runs on pull_request, merge_group, schedule, push and workflow_dispatch, not on $event" ;;
esac

train=
forced=
if [[ $ref == "$TRAIN_PREFIX"* ]]; then
  forced=true
  for allowed in "${TRAIN_ACTORS[@]}"; do
    if [ "$actor" = "$allowed" ]; then train=true; fi
  done
fi

if [ -n "$intent" ]; then
  [ -z "$job" ] && [ -z "$previous" ] ||
    refuse "a merge bot tree check cannot name a job or two-builds-previous"
  [[ $ref =~ ^refs/heads/gh-readonly-queue/main/pr-[1-9][0-9]*-[0-9a-f]{40}$ ]] ||
    refuse "a merge bot tree check must run on a merge group ref, not $ref"
  [[ $intent =~ ^${UUID_V7_RE}$ ]] ||
    refuse "merge-bot-intent must be a lowercase UUIDv7"
  [[ $migration_base =~ ^[0-9a-f]{40}$ ]] ||
    refuse "a merge bot tree check must name a 40-character lowercase hexadecimal migration-base"
  route group "the merge bot's tree check $intent of $ref"
fi

if [ -n "$job" ]; then
  known=
  for work in "${WORK_JOBS[@]}"; do
    if [ "$job" = "$work" ]; then known=true; fi
  done
  [ -n "$known" ] || refuse "job '$job' is no job a dispatch can name; name one of ${WORK_JOBS[*]}"
  [ -z "$previous" ] || refuse "two-builds-previous selects the release comparison, which is its own route; dispatch it without job '$job'"
  [ -z "$train" ] || refuse "a dispatch of $ref by $actor is the train, which starts every job; dispatch it without job '$job'"
  route named "job $job, dispatched on $ref"
fi

if [ -n "$previous" ]; then
  [ "$ref" != refs/heads/main ] || refuse "two-builds-previous runs the release comparison at a release's tag or a branch, not on refs/heads/main"
  [ -z "$train" ] || refuse "two-builds-previous cannot ride the train: dispatch $ref without it"
  [ -z "$forced" ] || refuse "a dispatch of $ref by $actor, who does not drive the train, must name a job"
  route release "two-builds-previous $previous, dispatched on $ref"
fi

[ "$ref" != refs/heads/main ] || route full "a dispatch of refs/heads/main"
[ -z "$train" ] || route group "the train, $ref, dispatched by $actor"
[ -z "$forced" ] || refuse "a dispatch of $ref by '$actor', who does not drive the train, must name a job (one of ${WORK_JOBS[*]})"
refuse "a dispatch of $ref, which is not refs/heads/main, must name a job (one of ${WORK_JOBS[*]}) or two-builds-previous"
