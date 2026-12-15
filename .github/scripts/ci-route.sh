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
#   group         a merge_group event; a workflow_dispatch of a refs/heads/force-march/ ref that
#                 sjawhar or sjawhar-agent[bot] started (the train); or the merge bot's dispatch, a
#                 workflow_dispatch of a refs/heads/automation/merge-bot/ ref (a staging) or a
#                 refs/heads/gh-readonly-queue/main/ ref (a merge group's final tree) that sets
#                 merge-bot-staging true, with migration-base and with or without the intent, and
#                 names neither a job nor two-builds-previous. A merge-bot dispatch that carries
#                 merge-bot-intent must also carry merge-bot-staging true; ci-route.sh refuses one
#                 that does not (below);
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
#   labels        a workflow_dispatch of any ref but the train naming `targets`, a space-separated
#                 list of test labels, and no job, two-builds-previous or merge-bot input (a proof
#                 run of a few tests): exactly those tests, each in its class's legs. `targets` and
#                 the three test jobs start; a class the list names nothing of takes one empty leg.
# Refused, with an ::error:: naming why, and exit 1:
#   * an event ci.yaml does not run on;
#   * a job no route starts (only the work jobs below can be named);
#   * two-builds-previous beside a job, on main, or on a train dispatch;
#   * a job on a train dispatch, which starts every job, so the job would select nothing;
#   * targets beside a job, two-builds-previous or a merge-bot input, or on the train, and a word
#     of it that is not one label of this repository (//package or //package:name, no wildcard);
#   * merge-bot-staging or merge-bot-intent beside a job or two-builds-previous, or on any ref but
#     the bot's two prefixes, and merge-bot-staging neither true, false nor empty;
#     merge-bot-intent without merge-bot-staging true, beside a round-trips other than default,
#     or not a UUID (of either case); and merge-bot-staging true with no migration-base;
#   * a refs/heads/force-march/ dispatch by any other actor that names no job;
#   * any other dispatch off main that names neither a job nor two-builds-previous.
#
# The ref and the actor are compared exactly, where GitHub's expressions ignore case: a dispatch of
# refs/heads/Main, or of refs/heads/Force-March/x, that names no job, targets or two-builds-previous
# is refused here although a job's `if:` reads it as main or as the train. Such a run starts
# nothing, since every work job needs `targets`. One that names a job or targets runs that route
# alone: the main and train clauses of the jobs' `if:` admit no such input.
#
# Inputs, from the runner and from the step's env:
#   GITHUB_EVENT_NAME, GITHUB_REF, GITHUB_TRIGGERING_ACTOR   as Actions sets them;
#   CI_JOB                 the dispatch's `job` input, empty or unset elsewhere;
#   TARGETS                the dispatch's `targets` input, empty or unset elsewhere;
#   TWO_BUILDS_PREVIOUS    the dispatch's `two-builds-previous` input, empty or unset elsewhere;
#   MERGE_BOT_STAGING      the dispatch's `merge-bot-staging` input, true or false, empty or unset
#                          elsewhere;
#   MERGE_BOT_INTENT       the dispatch's `merge-bot-intent` input, empty or unset elsewhere;
#   MIGRATION_BASE         the dispatch's `migration-base` input, empty or unset elsewhere;
#   ROUND_TRIPS            the dispatch's `round-trips` input, default when the dispatch leaves it,
#                          empty or unset elsewhere.
# Stdout holds the route and nothing else; the line that says why goes to stderr.
#
# Usage: .github/scripts/ci-route.sh
set -euo pipefail

# The jobs of ci.yaml a dispatch may name: the test jobs and the two retained native leg jobs.
WORK_JOBS=(test-arm64 test-x86_64 test-browser envoy-go-legs envoy-go-race-docs)
# The actors whose dispatch of a refs/heads/force-march/ ref is the train (the group route).
TRAIN_ACTORS=(sjawhar 'sjawhar-agent[bot]')
TRAIN_PREFIX=refs/heads/force-march/
# The refs the merge bot dispatches ci.yaml on: a staging's numbered push, and a merge group's
# branch, whose final tree no staging tested.
MERGE_BOT_PREFIXES=(refs/heads/automation/merge-bot/ refs/heads/gh-readonly-queue/main/)

event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
ref=${GITHUB_REF:?GITHUB_REF must name the ref the run is of}
actor=${GITHUB_TRIGGERING_ACTOR:-}
job=${CI_JOB:-}
labels=${TARGETS:-}
previous=${TWO_BUILDS_PREVIOUS:-}
staging=${MERGE_BOT_STAGING:-}
intent=${MERGE_BOT_INTENT:-}
migration_base=${MIGRATION_BASE:-}
round_trips=${ROUND_TRIPS:-}
UUID='^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'
# One label of this repository: //package, or //package:name. No quote, space or `$` can reach the
# query targets.py writes, and the wildcards (`...`, :all, :all-targets) are refused below.
LABEL='^//[A-Za-z0-9_./+-]*(:[A-Za-z0-9_.+=,@~/-]+)?$'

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
  for allowed in "${TRAIN_ACTORS[@]}"; do
    if [ "$actor" = "$allowed" ]; then train=true; fi
  done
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
  [ -z "$labels" ] || refuse "$given is the merge bot's group route, which requests every test; dispatch it without targets"
  on_bot_ref=
  for prefix in "${MERGE_BOT_PREFIXES[@]}"; do
    if [[ $ref == "$prefix"* ]]; then on_bot_ref=true; fi
  done
  [ -n "$on_bot_ref" ] || refuse "$given is the merge bot's, which dispatches only refs under ${MERGE_BOT_PREFIXES[*]}, not $ref"
  if [ -n "$intent" ]; then
    [ "$staging" = true ] || refuse "merge-bot-intent needs merge-bot-staging true: the bot binds a run by its intent only on its staging dispatch"
    [[ $intent =~ $UUID ]] || refuse "merge-bot-intent '$intent' is not a UUID"
    [ -z "$round_trips" ] || [ "$round_trips" = default ] ||
      refuse "merge-bot-intent runs the workflow's default round-trips, not '$round_trips'"
  fi
  [ "$staging" != true ] || [ -n "$migration_base" ] ||
    refuse "merge-bot-staging needs migration-base, the main commit the staged tree was built on"
  route group "the merge bot's dispatch of $ref ($given)"
fi

# A proof run of the tests targets names, through the test jobs' legs.
if [ -n "$labels" ]; then
  [ -z "$job" ] || refuse "targets runs the tests it names in their own classes; dispatch it without job '$job'"
  [ -z "$previous" ] || refuse "targets cannot ride the release comparison; dispatch it without two-builds-previous"
  [ -z "$train" ] || refuse "a dispatch of $ref by $actor is the train, which requests every test; dispatch it without targets"
  # Every line: targets.py splits the whole input, so each of its words is checked here.
  read -r -d '' -a words <<< "$labels" || true
  [ "${#words[@]}" -gt 0 ] || refuse "targets holds no label"
  for label in "${words[@]}"; do
    [[ $label =~ $LABEL ]] || refuse "targets word '$label' is not one label of this repository (//package:name)"
    case $label in
      *...* | *:all | *:all-targets) refuse "targets word '$label' is a wildcard; name each test" ;;
    esac
  done
  route labels "${#words[@]} label(s) in targets, dispatched on $ref"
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
