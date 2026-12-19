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
#   pull_request  a pull_request event: the tests bazel-diff finds impacted against the base,
#                 without the targets tagged slow or merge-group-placement. Every job starts.
#   group         a merge_group event; a workflow_dispatch of a refs/heads/force-march/ ref whose
#                 actor, who started the run and stays its actor on each re-run, is sjawhar or
#                 sjawhar-agent[bot] (the train); or the merge bot's dispatch, a
#                 workflow_dispatch of a refs/heads/automation/merge-bot/ ref (a staging) or a
#                 refs/heads/gh-readonly-queue/main/ ref (a merge group's final tree) that sets
#                 merge-bot-staging and names neither a job nor
#                 two-builds-previous. A merge-bot dispatch that carries merge-bot-intent must
#                 also carry merge-bot-staging true; ci-route.sh refuses one that does not (below);
#                 first attempt or re-run: every required test, slow included, without the targets
#                 tagged merge-group-excluded; Bazel's test cache answers the tests the change did
#                 not touch (root R6). Every job starts. A merge group's or the bot's re-run attempt
#                 starts them too, and ci-ok fails it: such a run is tested once.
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
#   * a job no route starts (only the work jobs below can be named);
#   * two-builds-previous beside a job, on main, or on a train dispatch;
#   * a job on a train dispatch, which starts every job, so the job would select nothing;
#   * merge-bot-staging or merge-bot-intent beside a job or two-builds-previous, or on any ref but
#     the bot's two prefixes, and merge-bot-staging neither true, false nor empty; and, as #9216's
#     scope step refused them, merge-bot-intent beside anything but merge-bot-staging true or not
#     a UUID, and merge-bot-staging true with no migration-base;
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
#   TWO_BUILDS_PREVIOUS    the dispatch's `two-builds-previous` input, empty or unset elsewhere;
#   MERGE_BOT_STAGING      the dispatch's `merge-bot-staging` input, true or false, empty or unset
#                          elsewhere;
#   MERGE_BOT_INTENT       the dispatch's `merge-bot-intent` input, empty or unset elsewhere;
#   MIGRATION_BASE         the dispatch's `migration-base` input, empty or unset elsewhere.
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
# The refs the merge bot dispatches ci.yaml on: a staging's numbered push, and a merge group's
# branch, whose final tree no staging tested.
MERGE_BOT_PREFIXES=(refs/heads/automation/merge-bot/ refs/heads/gh-readonly-queue/main/)

event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
ref=${GITHUB_REF:?GITHUB_REF must name the ref the run is of}
actor=${GITHUB_ACTOR:-}
triggering=${GITHUB_TRIGGERING_ACTOR:-}
job=${CI_JOB:-}
previous=${TWO_BUILDS_PREVIOUS:-}
staging=${MERGE_BOT_STAGING:-}
intent=${MERGE_BOT_INTENT:-}
migration_base=${MIGRATION_BASE:-}
UUID='^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'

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
  workflow_dispatch) ;;
  *) refuse "ci.yaml runs on pull_request, merge_group, schedule and workflow_dispatch, not on $event" ;;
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

# The merge bot's dispatch: a staging (merge-bot-staging) or the intent a check of the bot binds a
# run by (merge-bot-intent, which the run's title carries). It is a merge group of the bot's, so
# it starts every job, on the bot's refs alone.
case $staging in
  true | false | '') ;;
  *) refuse "merge-bot-staging is '$staging', not true or false" ;;
esac
if [ "$staging" = true ] || [ -n "$intent" ]; then
  given=merge-bot-intent
  [ "$staging" != true ] || given=merge-bot-staging
  [ -z "$job" ] || refuse "$given is the merge bot's group route, which starts every job; dispatch it without job '$job'"
  [ -z "$previous" ] || refuse "$given is the merge bot's group route; dispatch it without two-builds-previous"
  on_bot_ref=
  for prefix in "${MERGE_BOT_PREFIXES[@]}"; do
    if [[ $ref == "$prefix"* ]]; then on_bot_ref=true; fi
  done
  [ -n "$on_bot_ref" ] || refuse "$given is the merge bot's, which dispatches only refs under ${MERGE_BOT_PREFIXES[*]}, not $ref"
  if [ -n "$intent" ]; then
    [ "$staging" = true ] || refuse "merge-bot-intent needs merge-bot-staging true: the bot binds a run by its intent only on its staging dispatch"
    [[ $intent =~ $UUID ]] || refuse "merge-bot-intent '$intent' is not a UUID"
  fi
  [ "$staging" != true ] || [ -n "$migration_base" ] ||
    refuse "merge-bot-staging needs migration-base, the main commit the staged tree was built on"
  route group "the merge bot's dispatch of $ref ($given)"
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
