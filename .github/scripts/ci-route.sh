#!/usr/bin/env bash
set -euo pipefail

WORK_JOBS=(test-arm64 test-x86_64 test-browser)
TRAIN_ACTORS=(sjawhar 'sjawhar-agent[bot]')
TRAIN_PREFIX=refs/heads/force-march/
MERGE_BOT_PREFIX=refs/heads/automation/merge-bot/

event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
ref=${GITHUB_REF:?GITHUB_REF must name the ref the run is of}
actor=${GITHUB_TRIGGERING_ACTOR:-}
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
