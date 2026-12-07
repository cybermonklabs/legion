#!/usr/bin/env bash
# The selector of the merge queue's replacement run. ci-request.sh, the admission step of ci.yaml's
# changes job, hands it every workflow_dispatch that names replaces-run or attempt, or sets
# reconcile=true, before any other mode of a dispatch is tried, a dispatch of main among them. A
# replacement run runs again the one unit of work that a merge_group run of ci.yaml lost to a cancel
# from outside its run or to a lost runner, as the queue's verdict (INFRA-7845's producer, which
# INFRA-7800 carries) dispatches it: github-actions[bot], on the group's
# refs/heads/gh-readonly-queue/ branch, at the group's head, naming the replaced run in
# replaces-run, the lost unit in job and its try in attempt. It takes the unit and the base from
# the record that run uploaded (the artifact merge-group-work, in the format of INFRA-7845's spec
# v28) and from that run's own shard plan, and selects nothing anew. Until the producer lands no
# run uploads a record, so every replacement is refused.
#
# What it accepts, in this order; the first test that fails is the refusal, which writes
# dispatch_mode=refused and a refusal naming the cause, and nothing else, prints a notice holding
# the reason and exits 0:
#   - pull-request, head-sha, issue, check and two-builds-previous are all empty and
#     formal-models-deep is not true: a replacement names job, replaces-run and attempt alone;
#   - replaces-run is a positive integer, and attempt 1 or 2;
#   - job names a unit in one of three forms: shard:<entry>, browser:<entry> or lint:<entry>, a
#     lost entry of a matrix job; browser-report or priority-conflicts; or changes. pr-title is
#     never replaced;
#   - reconcile=true only beside job=browser-report (Decision 40): such a run is planned as any
#     replacement of a lost browser-report, and reconcile is its label alone;
#   - GITHUB_TRIGGERING_ACTOR and GITHUB_ACTOR are both github-actions[bot], so a person's re-run
#     of a replacement, a bot's re-run of a person's dispatch and an App's dispatch are refused;
#   - GITHUB_REF starts with refs/heads/gh-readonly-queue/, and the checked-out commit is
#     GITHUB_SHA;
#   - the run replaces-run names (repos/<repo>/actions/runs/<id>) is a merge_group run of
#     .github/workflows/ci.yaml, on this ref's branch, at GITHUB_SHA;
#   - its latest jobs show the unit lost: the unit's job (shard (<entry>), browser (<entry>),
#     lint (<entry>) or, the one lint entry of a merge group, lint; or the job of that id) ended
#     with a conclusion other than success or skipped. The producer's classifier tells a cancel
#     from outside from the job's own failure; this selector reads the jobs list alone;
#   - the run lists exactly one unexpired artifact merge-group-work, whose zip holds
#     merge-group-work.json: a JSON object whose head_sha is GITHUB_SHA, whose event_base_sha is 40
#     lower-case hexadecimal characters, whose base_sha is that or null, whose base_source is
#     shard-plan, changes-base or none, and whose changes.result is a string. It is consistent:
#     base_source is none exactly where base_sha is null, a changes that succeeded recorded its base
#     from shard-plan, none only beside job=changes, every unit but changes needs a changes that
#     succeeded and changes one that did not. The step that uploaded the record is not read: the
#     list of unexpired artifacts is, so a record the list holds is recorded whatever that step
#     concluded;
#   - migration-base is empty or the recorded base, and empty beside a record with no base;
#   - for every unit but changes, the run lists exactly one unexpired artifact shard-plan, whose zip
#     holds the replaced run's shard-plan.json and its label files: its head is GITHUB_SHA, its
#     ci_base_sha is the recorded base, and it holds the entry a matrix unit names.
# A read that GitHub refuses at every attempt gh-read.sh's gh_read makes, a list or zip that cannot
# be read, a missing, expired, doubled or malformed record or plan: each is a refusal, never read
# as a record with no base.
#
# The base: the record's base_sha, the base the group's own changes measured against; never one
# found again, since main moves between the group's run and its replacement. Only a record whose
# base_source is none (its changes was lost before it recorded a base) lets the replacement take a
# base of its own: edited-migrations-base.sh, as for a dispatch that names no migration-base and
# replaces no run, finds the merge base of the checkout with main, fetched once from the checkout's
# origin, and that main snapshot is read back from refs/remotes/origin/main. The choice is written to
# $RUNNER_TEMP/ci-replacement-choice.json ({"base_sha", "main_sha", "head_sha", "replaces_run"})
# and printed in a notice before any output; where it cannot be written the step fails and writes
# no output, so no replacement marker is ever published without its choice. The record is never
# rewritten.
#
# What an accepted dispatch writes to $GITHUB_OUTPUT, each in the delimiter form, all at once, with
# a notice naming the unit, the replaced run, the attempt and the base:
#   dispatch_mode   replacement;
#   requested_job   the unit, as job names it: the planner's --requested-job;
#   replaces_run    the replaced run's id;
#   base_sha        the recorded base, or the fresh choice: the base step's and every base-reading
#                   target's base;
#   event_base_sha  the record's event_base_sha, the group's merge_group.base_sha. With
#                   replaces_run and base_sha it is the group's identity, which the
#                   priority-conflicts job hands priority-conflicts.sh, merge-group-entries.sh and
#                   edited-migrations-base.sh as REPLACES_RUN, MERGE_GROUP_BASE and
#                   MERGE_GROUP_EVENT_BASE (their headers);
#   replaces_plan   for every unit but changes: the downloaded shard-plan.json, unchanged, with its
#                   shard-plan-labels/ beside it, under RUNNER_TEMP: the planner's --replaces-plan,
#                   which replays the lost entry as the replaced run had it;
#   main_sha        for the fresh choice alone: the main commit its base was found from.
# reconcile adds no output.
#
# Its environment, each input through the step's env:, never interpolated into its run: JOB,
# REPLACES_RUN, ATTEMPT, RECONCILE and MIGRATION_BASE; PULL_REQUEST, HEAD_SHA, ISSUE, CHECK,
# TWO_BUILDS_PREVIOUS and FORMAL_MODELS_DEEP, which a replacement leaves empty (or false); GH_TOKEN
# and STEP_TIMEOUT_MINUTES, for gh-read.sh; and the runner's GITHUB_ACTOR, GITHUB_TRIGGERING_ACTOR,
# GITHUB_REF, GITHUB_SHA, GITHUB_REPOSITORY, GITHUB_OUTPUT and RUNNER_TEMP. Every list is read as
# an explicit GET of every page, 100 a page. A fault of the script (an output it cannot write, a
# failed git, jq or unzip on data it already holds, a choice it cannot keep) fails the step and is
# never a refusal.
#
# Run from the checkout's root, as ci-request.sh hands it on: .github/scripts/ci-replacement.sh
# Its tests are in ci-replacement.test.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

bot='github-actions[bot]'
sha_shape='^[0123456789abcdef]{40}$'

# The step's outputs, each in the delimiter form, held until finish writes them all at once.
records=''
# put <name> <value>: one output.
put() {
  local delimiter record
  delimiter=ghadelimiter_$(< /proc/sys/kernel/random/uuid)
  if [[ $2 == *"$delimiter"* ]]; then
    echo "ci-replacement.sh: the value of $1 holds its delimiter $delimiter" >&2
    exit 1
  fi
  printf -v record '%s<<%s\n%s\n%s\n' "$1" "$delimiter" "$2" "$delimiter"
  records+=$record
}
# finish: writes the outputs to $GITHUB_OUTPUT in one append; one that cannot be written fails
# the step here, before any notice says what was decided.
finish() { printf '%s' "$records" >> "$GITHUB_OUTPUT"; }

# escaped <text>: the text with %, CR and LF escaped, as the message of a workflow command.
escaped() {
  local text=${1//%/%25}
  text=${text//$'\r'/%0D}
  printf '%s' "${text//$'\n'/%0A}"
}

# refuse <reason>: the replacement is refused, and the step ends here, successfully.
refuse() {
  records=''
  put dispatch_mode refused
  put refusal "$1"
  finish
  echo "::notice title=ci replacement::refused: $(escaped "$1")"
  exit 0
}

for named in pull-request:PULL_REQUEST head-sha:HEAD_SHA issue:ISSUE check:CHECK two-builds-previous:TWO_BUILDS_PREVIOUS; do
  variable=${named#*:}
  [ -z "${!variable}" ] ||
    refuse "${named%%:*} is named beside a replacement's inputs: a replacement names job, replaces-run and attempt alone"
done
[ "$FORMAL_MODELS_DEEP" != true ] ||
  refuse "formal-models-deep is true beside a replacement's inputs: a replacement names job, replaces-run and attempt alone"
[ -n "$REPLACES_RUN" ] || refuse "no replaces-run is named: a replacement names the merge_group run whose work it runs again"
[[ $REPLACES_RUN =~ ^[123456789][0123456789]*$ ]] || refuse "replaces-run '$REPLACES_RUN' is not a positive integer"
[[ $ATTEMPT =~ ^[12]$ ]] || refuse "attempt '$ATTEMPT' is neither 1 nor 2: a group's work is replaced twice at most"
run=$REPLACES_RUN

[ -n "$JOB" ] || refuse "no job is named: a replacement names in job the unit its replaced run lost"
entry=''
case $JOB in
  browser-report | priority-conflicts | changes) unit_job=$JOB ;;
  shard:?* | browser:?* | lint:?*)
    unit_job=${JOB%%:*}
    entry=${JOB#*:}
    ;;
  pr-title) refuse "job pr-title is never replaced: it stays a required check of its own" ;;
  *) refuse "job '$JOB' is no unit a replacement names: shard:<entry>, browser:<entry>, lint:<entry>, browser-report, priority-conflicts or changes" ;;
esac
[ "$RECONCILE" != true ] || [ "$JOB" = browser-report ] ||
  refuse "reconcile=true is admitted only on a replacement of browser-report, and job is $JOB"

[ "$GITHUB_TRIGGERING_ACTOR" = "$bot" ] ||
  refuse "this run's triggering actor is $GITHUB_TRIGGERING_ACTOR, and only $bot runs a replacement"
[ "$GITHUB_ACTOR" = "$bot" ] || refuse "this run's actor is $GITHUB_ACTOR, and only $bot dispatches a replacement"
[[ $GITHUB_REF == refs/heads/gh-readonly-queue/* ]] ||
  refuse "the ref $GITHUB_REF is no refs/heads/gh-readonly-queue/ branch, where the merge queue runs a replacement"
checkout=$(git rev-parse HEAD)
[ "$checkout" = "$GITHUB_SHA" ] || refuse "the checked-out commit $checkout is not this run's commit $GITHUB_SHA"

if ! run_object=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run"); then
  refuse "the read of run $run, which replaces-run names, failed"
fi
# Joined by the unit separator, which no field holds and which read does not run together.
run_fields=$(jq -r '[.path, .event, .head_branch, .head_sha] | map(. // "" | tostring) | join("\u001f")' <<<"$run_object")
IFS=$'\x1f' read -r run_path run_event run_branch run_head <<<"$run_fields"
[ "$run_path" = .github/workflows/ci.yaml ] || refuse "run $run is a run of $run_path, not of .github/workflows/ci.yaml"
[ "$run_event" = merge_group ] || refuse "run $run is a $run_event run, not a merge_group run"
[ "$run_branch" = "${GITHUB_REF#refs/heads/}" ] ||
  refuse "run $run is a run of $run_branch, not of this run's ${GITHUB_REF#refs/heads/}"
[ "$run_head" = "$GITHUB_SHA" ] || refuse "run $run is a run at $run_head, not at this run's commit $GITHUB_SHA"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

if ! gh_read gh api --paginate -X GET "repos/$GITHUB_REPOSITORY/actions/runs/$run/jobs" -f filter=latest \
  -f per_page=100 --jq '.jobs[]' > "$work/jobs.lines"; then
  refuse "the read of run $run's jobs failed"
fi
jq -s '.' "$work/jobs.lines" > "$work/jobs.json"
# The names the jobs API gives the unit's job: a matrix entry's under its job's name, and on a merge
# group the one entry of lint under lint itself.
case $unit_job in
  shard | browser) names=("$unit_job ($entry)") ;;
  lint)
    names=("lint ($entry)")
    [ "$entry" != lint ] || names+=(lint)
    ;;
  *) names=("$JOB") ;;
esac
listed=$(jq -c --args '[.[] | select(.name as $name | $ARGS.positional | index($name) != null)
  | {name, status, conclusion}]' "${names[@]}" < "$work/jobs.json")
[ "$listed" != '[]' ] || refuse "run $run lists no job ${names[0]}, so job=$JOB names no work it lost"
jq -e 'any(.[]; .status == "completed" and (.conclusion | IN("success", "skipped") | not))' <<<"$listed" > /dev/null ||
  refuse "run $run's job ${names[0]} ended $(jq -r 'map("\(.status) \(.conclusion // "")") | join(", ")' <<<"$listed"), so job=$JOB names no work it lost"

if ! gh_read gh api --paginate -X GET "repos/$GITHUB_REPOSITORY/actions/runs/$run/artifacts" -f per_page=100 \
  --jq '.artifacts[]' > "$work/artifacts.lines"; then
  refuse "the read of run $run's artifacts failed"
fi
jq -s '.' "$work/artifacts.lines" > "$work/artifacts.json"

# download <artifact name> <zip>: the zip of the one unexpired artifact of that name the run lists,
# written to <zip>; refuses where the run lists none, or more than one, or the read fails. The zip
# passes through gh_read as base64 text, since gh_read hands on its command's stdout as text.
download() {
  local name=$1 found url text
  found=$(jq -c --arg name "$name" '[.[] | select(.name == $name and (.expired | not))]' "$work/artifacts.json")
  [ "$(jq length <<<"$found")" = 1 ] ||
    refuse "run $run lists $(jq length <<<"$found") unexpired artifacts $name, and a replacement reads exactly one"
  url=$(jq -r '.[0].archive_download_url // ""' <<<"$found")
  [ -n "$url" ] || refuse "run $run's artifact $name names no archive_download_url"
  if ! text=$(gh_read bash -o pipefail -c 'gh api "$1" | base64 -w0' zip "$url"); then
    refuse "the read of run $run's artifact $name failed"
  fi
  base64 -d <<<"$text" > "$2"
}

download merge-group-work "$work/merge-group-work.zip"
if ! record=$(unzip -p "$work/merge-group-work.zip" merge-group-work.json 2> /dev/null) || [ -z "$record" ]; then
  refuse "run $run's artifact merge-group-work holds no merge-group-work.json"
fi
jq -e 'type == "object"' <<<"$record" > /dev/null 2>&1 || refuse "run $run's merge-group-work.json is no JSON object"
record_fields=$(jq -r '[.head_sha, .base_sha, .event_base_sha, .base_source, .changes.result?] | map(. // "" | tostring) | join("\u001f")' <<<"$record")
IFS=$'\x1f' read -r record_head base event_base source result <<<"$record_fields"
jq -e --arg head "$GITHUB_SHA" '.head_sha | type == "string" and . == $head' <<<"$record" > /dev/null ||
  refuse "the record's head_sha $record_head is not this run's commit $GITHUB_SHA"
jq -e --arg shape "$sha_shape" '.event_base_sha | type == "string" and test($shape)' <<<"$record" > /dev/null ||
  refuse "the record's event_base_sha $event_base is not 40 lower-case hexadecimal characters"
jq -e --arg shape "$sha_shape" 'has("base_sha") and (.base_sha == null or (.base_sha | type == "string" and test($shape)))' \
  <<<"$record" > /dev/null ||
  refuse "the record's base_sha $base is neither JSON null nor 40 lower-case hexadecimal characters"
jq -e '.base_source | type == "string" and IN("shard-plan", "changes-base", "none")' <<<"$record" > /dev/null ||
  refuse "the record's base_source '$source' is none of shard-plan, changes-base and none"
jq -e '.changes.result? | type == "string" and . != ""' <<<"$record" > /dev/null ||
  refuse "the record holds no changes.result, the replaced run's changes result"
jq -e '(.base_source == "none") == (.base_sha == null)' <<<"$record" > /dev/null ||
  refuse "the record's base_source $source and its base_sha ${base:-null} disagree: base_source is none exactly where base_sha is null"
[ "$result" != success ] || [ "$source" = shard-plan ] ||
  refuse "the record's base_source is $source beside a changes that ended success, which records its base from shard-plan"
if [ "$JOB" = changes ]; then
  [ "$result" != success ] || refuse "the recorded changes ended success, so job=changes names no lost changes of run $run"
else
  [ "$source" != none ] ||
    refuse "the record's base_source is none: run $run's changes was lost before it recorded a base, and only job=changes replaces that work"
  [ "$result" = success ] || refuse "the recorded changes ended $result, so only job=changes replaces the work of run $run"
fi
if [ "$source" = none ]; then
  [ -z "$MIGRATION_BASE" ] ||
    refuse "migration-base $MIGRATION_BASE is named beside a record that recorded no base, whose replacement takes one base from one main snapshot"
else
  [ -z "$MIGRATION_BASE" ] || [ "$MIGRATION_BASE" = "$base" ] ||
    refuse "migration-base $MIGRATION_BASE is not the base $base that run $run recorded"
fi

# The replaced run's plan, extracted under RUNNER_TEMP for the planner's --replaces-plan.
replaces_plan=''
if [ "$JOB" != changes ]; then
  download shard-plan "$work/shard-plan.zip"
  plan_dir=$(mktemp -d "$RUNNER_TEMP/ci-replacement-plan.XXXXXX")
  unzip -q "$work/shard-plan.zip" -d "$plan_dir" 2> /dev/null ||
    refuse "run $run's artifact shard-plan is no zip this step can read"
  replaces_plan=$plan_dir/shard-plan.json
  jq -e 'type == "object"' "$replaces_plan" > /dev/null 2>&1 ||
    refuse "run $run's artifact shard-plan holds no shard-plan.json that is a JSON object"
  plan_head=$(jq -r '.head // "" | tostring' "$replaces_plan")
  [ "$plan_head" = "$GITHUB_SHA" ] || refuse "run $run's shard plan is of head $plan_head, not of this run's commit $GITHUB_SHA"
  plan_base=$(jq -r '.ci_base_sha // "" | tostring' "$replaces_plan")
  [ "$plan_base" = "$base" ] ||
    refuse "run $run's shard plan names ci_base_sha $plan_base, not the base $base its record holds"
  if [ -n "$entry" ]; then
    jq -e --arg job "$unit_job" --arg entry "$entry" 'any(.[$job][]?; .entry == $entry)' "$replaces_plan" > /dev/null ||
      refuse "run $run's shard plan holds no $unit_job entry $entry"
  fi
fi

main_sha=''
if [ "$source" = none ]; then
  # The merge base with main, as a dispatch that names no migration-base and replaces no run takes
  # it: main fetched once, and that snapshot pinned by its sha for every deeper fetch.
  status=0
  base=$(REPLACES_RUN='' MERGE_GROUP_BASE='' MIGRATION_BASE='' "$script_dir/edited-migrations-base.sh") ||
    status=$?
  [ "$status" -eq 0 ] ||
    refuse "the base of run $run's lost changes, which recorded none, could not be found against main (edited-migrations-base.sh exited $status)"
  main_sha=$(git rev-parse --verify refs/remotes/origin/main)
  [[ $base =~ $sha_shape && $main_sha =~ $sha_shape ]] ||
    refuse "the base $base and the main snapshot $main_sha of run $run's lost changes are not both commits"
  # Kept apart from the record, which is never rewritten, and before any output: a choice that
  # cannot be kept fails the step, and no replacement marker or base is published.
  if ! choice=$(mktemp "$RUNNER_TEMP/ci-replacement-choice.XXXXXX") ||
    ! jq -n --arg base "$base" --arg main "$main_sha" --arg head "$GITHUB_SHA" --arg run "$run" \
      '{base_sha: $base, main_sha: $main, head_sha: $head, replaces_run: $run}' > "$choice" ||
    ! mv "$choice" "$RUNNER_TEMP/ci-replacement-choice.json"; then
    echo "::error::ci-replacement.sh could not keep its choice of base for run $run's lost changes in $RUNNER_TEMP/ci-replacement-choice.json, so it publishes no replacement" >&2
    exit 1
  fi
  echo "::notice title=ci replacement choice::base_sha=$base main_sha=$main_sha head_sha=$GITHUB_SHA replaces_run=$run"
fi

put dispatch_mode replacement
put requested_job "$JOB"
put replaces_run "$run"
put base_sha "$base"
put event_base_sha "$event_base"
[ -z "$replaces_plan" ] || put replaces_plan "$replaces_plan"
[ -z "$main_sha" ] || put main_sha "$main_sha"
finish
label=''
[ "$RECONCILE" != true ] || label=' (reconcile)'
echo "::notice title=ci replacement::accepted job=$(escaped "$JOB")$label, replacing run $run's lost ${names[0]}, attempt $ATTEMPT, over base $base (base_source $source)"
