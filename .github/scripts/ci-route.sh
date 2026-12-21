#!/usr/bin/env bash
# ci-route: the one validator of a run of .github/workflows/ci.yaml. The first step of its
# `targets` job runs it, before any other work. It reads the event, the ref, who started the run,
# who started this attempt of it and the dispatch's inputs; it prints the run's route and refuses
# the runs no route admits. It decides nothing any other job reads: every job of ci.yaml reads the
# same event fields directly in its `if:`, and every work job needs `targets`, so a refusal here,
# which fails the step and with it `targets`, starts no work job whatever those conditions say.
# ci-route.test.sh holds the two in agreement: one case per route and per refusal, each run through
# this script and through every job's `if:` with .github/scripts/workflow_expressions.py.
#
# The routes, and what `targets` selects on each (.github/scripts/ci-targets/targets.py):
#   pull_request  a pull_request event: the tests bazel-diff finds impacted against the base whose
#                 timeout is short or moderate and that are not tagged external, and the reached
#                 targets `build` builds. gate, pr-title and ci-ok start; targets, build and every
#                 test job too unless the pull request is a draft, build and the test jobs only
#                 where the gate decided check. The merge group or the train runs the rest.
#   group         a merge_group event; a push of a refs/heads/automation/merge-bot/ branch, the
#                 merge bot's staging, which ci.yaml's push trigger admits alone; or a
#                 workflow_dispatch of a refs/heads/force-march/ ref whose actor, who started the
#                 run and stays its actor on each re-run, is sjawhar or sjawhar-agent[bot] (the
#                 train); first attempt or re-run: every required test, without the
#                 targets tagged merge-group-excluded; Bazel's test cache answers the tests the
#                 change did not touch (root R6). Every job starts. A merge group's re-run attempt
#                 starts them too, as GitHub's retry; the bot's staging re-run starts them, and ci-ok
#                 fails it: the bot reads attempt 1 alone.
#   full          a schedule event, or a workflow_dispatch of refs/heads/main naming neither a job
#                 nor two-builds-previous (the dispatch main-bypass-check.yaml makes): every test.
#                 Every job starts.
#   release       a workflow_dispatch off main naming two-builds-previous and no job (the dispatch
#                 release-envoy-listener.yaml makes): the targets tagged release-comparison, all
#                 of them x86_64, so `targets` and test-x86_64 start.
#   named         a workflow_dispatch naming one work job of ci.yaml: that job's whole class.
#                 `targets` and that job start.
# Refused, with an ::error:: naming why, and exit 1:
#   * an event ci.yaml does not run on, and a push of any branch but the merge bot's;
#   * a job no route starts (only the work jobs below can be named);
#   * two-builds-previous beside a job, on main, or on a train dispatch;
#   * a job on a train dispatch, which starts every job, so the job would select nothing;
#   * a refs/heads/force-march/ dispatch by any other actor that names no job;
#   * an attempt of the train that any other actor started, as a re-run: a re-run of failed jobs
#     runs no `targets`, so ci-ok refuses that one;
#   * any other dispatch off main that names neither a job nor two-builds-previous.
#
# The ref and the actors are compared exactly, where GitHub's expressions ignore case: a dispatch of
# refs/heads/Main, or of refs/heads/Force-March/x, that names neither a job nor two-builds-previous
# is refused here although a job's `if:` reads it as main or as the train. Such a run starts nothing,
# since every work job needs `targets`. A named dispatch or a release comparison of such a ref takes
# the named or the release route; the main and train terms of ci.yaml's jobs need an empty `job` and
# an empty `two-builds-previous`, so it starts only that route's jobs.
#
# Inputs, from the runner and from the step's env:
#   GITHUB_EVENT_NAME, GITHUB_REF, GITHUB_ACTOR, GITHUB_TRIGGERING_ACTOR   as Actions sets them;
#   CI_JOB                 the dispatch's `job` input, empty or unset elsewhere;
#   TWO_BUILDS_PREVIOUS    the dispatch's `two-builds-previous` input, empty or unset elsewhere.
# Stdout holds the route and nothing else; the line that says why goes to stderr.
#
# Usage: .github/scripts/ci-route.sh
set -euo pipefail

# The jobs of ci.yaml a dispatch may name: the test jobs.
WORK_JOBS=(test-arm64 test-x86_64 test-browser)
# The actors whose dispatch of a refs/heads/force-march/ ref is the train (the group route), and who
# alone start its attempts.
TRAIN_ACTORS=(sjawhar 'sjawhar-agent[bot]')
TRAIN_PREFIX=refs/heads/force-march/
MERGE_BOT_PREFIX=refs/heads/automation/merge-bot/

event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
ref=${GITHUB_REF:?GITHUB_REF must name the ref the run is of}
actor=${GITHUB_ACTOR:-}
triggering=${GITHUB_TRIGGERING_ACTOR:-}
job=${CI_JOB:-}
previous=${TWO_BUILDS_PREVIOUS:-}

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
  push)
    [[ $ref == "$MERGE_BOT_PREFIX"* ]] || refuse "ci.yaml runs on a push of the merge bot's branches (${MERGE_BOT_PREFIX}*) alone, not of $ref"
    route group "the merge bot's staging push of $ref"
    ;;
  schedule) route full "the daily run" ;;
  workflow_dispatch) ;;
  *) refuse "ci.yaml runs on pull_request, merge_group, a push of the merge bot's branches, schedule and workflow_dispatch, not on $event" ;;
esac

train=
forced=
if [[ $ref == "$TRAIN_PREFIX"* ]]; then
  forced=true
  driven=
  for allowed in "${TRAIN_ACTORS[@]}"; do
    if [ "$actor" = "$allowed" ]; then train=true; fi
    if [ "$triggering" = "$allowed" ]; then driven=true; fi
  done
  [ -z "$train" ] || [ -n "$driven" ] ||
    refuse "this attempt of $actor's train, $ref, was started by '$triggering', who does not drive the train"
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
