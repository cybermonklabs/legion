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
# The routes, and what `targets` selects on each (.github/scripts/ci-targets/targets.py):
#   pull_request  a pull_request event: the tests bazel-diff finds impacted against the base whose
#                 timeout is short or moderate and that are not tagged external, and the reached
#                 targets `build` builds. gate, pr-title and ci-ok start; targets, build and every
#                 test job too unless the pull request is a draft, build and the test jobs only
#                 where the gate decided check. The merge group or the train runs the rest.
#   group         a merge_group event; a push of a refs/heads/automation/merge-bot/ branch, the
#                 merge bot's staging, which ci.yaml's push trigger admits alone; or a
#                 workflow_dispatch of a refs/heads/force-march/ ref that sjawhar or
#                 sjawhar-agent[bot] started (the train); first attempt or re-run: every required
#                 test, without the targets tagged merge-group-excluded; Bazel's test
#                 cache answers the tests the change did not touch (root R6). Every job starts. A
#                 merge group's re-run attempt starts them too, as GitHub's retry; the bot's staging
#                 re-run starts them, and ci-ok fails it: the bot reads attempt 1 alone.
#   full          a schedule event, or a workflow_dispatch of refs/heads/main naming neither a job
#                 nor two-builds-previous (the dispatch main-bypass-check.yaml makes): every test.
#                 Every job starts.
#   release       a workflow_dispatch off main naming two-builds-previous and no job (the dispatch
#                 release-envoy-listener.yaml makes): the targets tagged release-comparison, all
#                 of them x86_64, so `targets` and test-x86_64 start.
#   named         a workflow_dispatch naming one work job of ci.yaml: that job's whole class, or
#                 only the tests its labels input names. `targets` and that job start.
# Refused, with an ::error:: naming why, and exit 1:
#   * an event ci.yaml does not run on, and a push of any branch but the merge bot's;
#   * a job no route starts (only the work jobs below can be named);
#   * two-builds-previous beside a job, on main, or on a train dispatch;
#   * a job on a train dispatch, which starts every job, so the job would select nothing;
#   * labels with no job: labels names tests of the named job's class, which no other route reads;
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
#   CI_LABELS              the dispatch's `labels` input, empty or unset elsewhere; a blank one is
#                          no labels, as targets.py reads it;
#   TWO_BUILDS_PREVIOUS    the dispatch's `two-builds-previous` input, empty or unset elsewhere.
# Stdout holds the route and nothing else; the line that says why goes to stderr.
#
# Usage: .github/scripts/ci-route.sh
set -euo pipefail

# The jobs of ci.yaml a dispatch may name: the test jobs.
WORK_JOBS=(test-arm64 test-x86_64 test-browser)
# The actors whose dispatch of a refs/heads/force-march/ ref is the train (the group route).
TRAIN_ACTORS=(sjawhar 'sjawhar-agent[bot]')
TRAIN_PREFIX=refs/heads/force-march/
MERGE_BOT_PREFIX=refs/heads/automation/merge-bot/

event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
ref=${GITHUB_REF:?GITHUB_REF must name the ref the run is of}
actor=${GITHUB_TRIGGERING_ACTOR:-}
job=${CI_JOB:-}
labels=${CI_LABELS:-}
previous=${TWO_BUILDS_PREVIOUS:-}

# A message quotes dispatch inputs (job, labels, two-builds-previous); a newline or a carriage return
# in one would start a workflow command line of its own, so each message is one line.
say() {
  local message="$*"
  echo "${message//[$'\r\n']/ }" >&2
}

refuse() {
  say "::error::ci-route refuses this run, so no job of it starts: $*"
  exit 1
}

route() {
  say "ci-route: $1 ($2)"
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
  for allowed in "${TRAIN_ACTORS[@]}"; do
    if [ "$actor" = "$allowed" ]; then train=true; fi
  done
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

[[ ! $labels =~ [^[:space:]] ]] ||
  refuse "labels is read only beside job, the class its tests are of: name a job (one of ${WORK_JOBS[*]}) beside labels '$labels', or leave labels empty"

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
