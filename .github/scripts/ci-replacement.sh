#!/usr/bin/env bash
# The selector of the merge queue's replacement run, which the changes job's scope step
# (`.github/workflows/ci.yaml#changes`) runs through ci-scope.sh: that script hands it every
# workflow_dispatch whose event names replaces-run or attempt, before any other branch of the
# selector, a dispatch of main among them. A replacement run reruns the work that a merge_group run
# of ci.yaml lost to a cancel from outside its run or a lost runner, as the queue's verdict
# (dispatch://INFRA-7845's ci-ok-replace.sh) dispatches it: github-actions[bot], on the group's
# refs/heads/gh-readonly-queue/ branch, at the group's commit, naming the replaced run in
# replaces-run, the work in job and its try in attempt. It runs exactly the replaced run's work,
# from the record the replaced run uploaded (the artifact merge-group-work), and selects nothing
# anew.
#
# What it accepts, in this order; the first test that fails is the refusal, which writes
# requested_jobs=[] and a refusal naming its cause, prints a notice and exits 0 (refuse, in
# ci-scope-outputs.sh):
#   - job is named, and replaces-run is;
#   - pull-request, head-sha, issue, check, two-builds-previous and migration-base are all empty
#     (a migration-base would override the recorded base);
#   - GITHUB_TRIGGERING_ACTOR and GITHUB_ACTOR are both github-actions[bot], so a person's re-run of
#     a replacement, and a bot's re-run of a person's dispatch, are refused;
#   - GITHUB_REF starts with refs/heads/gh-readonly-queue/;
#   - replaces-run is a positive integer;
#   - the run it names (`repos/<repo>/actions/runs/<id>`) is of .github/workflows/ci.yaml, its event
#     merge_group, its head_branch this ref's branch and its head_sha GITHUB_SHA, which the checkout
#     is too;
#   - it lists exactly one unexpired artifact merge-group-work, whose zip holds merge-group-work.json:
#     a JSON object whose head_sha is GITHUB_SHA and event_base_sha a lowercase 40-digit SHA.
#     A successful router has base_source changes-outputs and a committed base_sha; a lost router
#     has changes-base and a committed SHA, or none and JSON null. Only a lost job=changes may use
#     none. Missing/unknown provenance, wrong JSON types and inconsistent router states are refused;
#   - job is a job id of ci.yaml other than ci-ok;
#   - the run's jobs (`jobs?filter=latest`, every page, one JSON array, INFRA-7845's jobs file) hold
#     a job of that work which `.github/scripts/ci-ok-replace.sh classify <jobs file> <name>` classes
#     outside. The work of a job's name is ci-job-graph.jq's work_of; for job=changes only the job
#     changes itself counts. A job of the work it cannot class (the classifier exits non-zero) is a
#     refusal, never a pass;
#   - a job other than changes needs the recorded changes to have succeeded.
# Any read that GitHub refuses after gh-read.sh's attempts is a refusal.
#
# What an accepted dispatch writes, with a notice naming the job, the replaced run and the attempt:
#   - merge_group_base, the record's base_sha, the base the group's own changes selected against,
#     and merge_group_event_base, its event_base_sha, the event's merge_group.base_sha; its being set
#     marks the run as merge-group work, and the group's head is the run's own commit;
#   - job=changes with a committed base: those two alone, so the paths filter runs over the
#     recorded range. Explicit none instead freezes one new canonical choice, then enables every
#     required merge-group flag and step gate with matched_filters=all, without diff selection.
#     The original manifest stays null. replacement_base and replacement_main record the new
#     choice separately, before any marker or work output; a notice records both in the run log.
#   - job=<J>: requested_jobs, J and its consumers (ci-job-graph.jq's consumers) as a JSON list; each
#     flag that the `if:` of one of them tests, and each step gate, written true only where its
#     recorded value is 'true'; and the recorded matched_filters. No other output.
#
# Every input reaches it through the step's env: or the event: JOB, PULL_REQUEST, HEAD_SHA, ISSUE,
# CHECK and TWO_BUILDS_PREVIOUS from the step's env:, replaces-run, attempt and migration-base from
# GITHUB_EVENT_PATH's inputs (ci.yaml hands the step no env: key for them). Its environment also
# holds GH_TOKEN and STEP_TIMEOUT_MINUTES (for gh-read.sh's wait), and the runner's
# GITHUB_TRIGGERING_ACTOR, GITHUB_ACTOR, GITHUB_REF, GITHUB_SHA, GITHUB_REPOSITORY and
# GITHUB_OUTPUT. It reads .github/workflows/ci.yaml and .github/wait-in-place-producers.yaml under
# its working directory. Any failure but a refusal fails the step, and so changes, on which a
# dispatch starts no work job.
#
# Run from the checkout's root, as ci-scope.sh hands it on: .github/scripts/ci-replacement.sh
# Its tests are in ci-replacement.test.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"
# shellcheck source=.github/scripts/ci-scope-outputs.sh
source "$script_dir/ci-scope-outputs.sh"

bot='github-actions[bot]'
sha_shape='^[0-9a-f]{40}$'
# input <name>: one input of the dispatch as its event carries it, empty when it holds none.
input() { jq -r --arg name "$1" '.inputs[$name] // ""' "$GITHUB_EVENT_PATH"; }
replaces=$(input replaces-run)
attempt=$(input attempt)
migration=$(input migration-base)

[ -n "$JOB" ] || refuse "no job is named: a replacement names in job the work its replaced run lost"
[ -n "$replaces" ] || refuse "attempt is named and no replaces-run: a replacement names the run it replaces"
for named in pull-request:PULL_REQUEST head-sha:HEAD_SHA issue:ISSUE check:CHECK two-builds-previous:TWO_BUILDS_PREVIOUS; do
  variable=${named#*:}
  [ -z "${!variable}" ] || refuse "${named%%:*} is named beside replaces-run: a replacement names job, replaces-run and attempt alone"
done
[ -z "$migration" ] || refuse "migration-base is named beside replaces-run, and would override the recorded base"
[ "$GITHUB_TRIGGERING_ACTOR" = "$bot" ] ||
  refuse "this run's triggering actor is $GITHUB_TRIGGERING_ACTOR, and only $bot runs a replacement"
[ "$GITHUB_ACTOR" = "$bot" ] || refuse "this run's actor is $GITHUB_ACTOR, and only $bot dispatches a replacement"
[[ $GITHUB_REF == refs/heads/gh-readonly-queue/* ]] ||
  refuse "the ref $GITHUB_REF is no refs/heads/gh-readonly-queue/ branch, where the merge queue runs a replacement"
[[ $replaces =~ ^[123456789][0123456789]*$ ]] || refuse "replaces-run '$replaces' is not a positive integer"

if ! run=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$replaces"); then
  refuse "the read of run $replaces, which replaces-run names, failed"
fi
# Joined by the unit separator, which no field can hold and which `read` does not run together.
run_fields=$(jq -r '[.path, .event, .head_branch, .head_sha] | map(. // "" | tostring) | join("\u001f")' <<<"$run")
IFS=$'\x1f' read -r run_path run_event run_branch run_head <<<"$run_fields"
[ "$run_path" = .github/workflows/ci.yaml ] || refuse "run $replaces is a run of $run_path, not of .github/workflows/ci.yaml"
[ "$run_event" = merge_group ] || refuse "run $replaces is a $run_event run, not a merge_group run"
[ "$run_branch" = "${GITHUB_REF#refs/heads/}" ] || refuse "run $replaces is a run of $run_branch, not of this run's ${GITHUB_REF#refs/heads/}"
[ "$run_head" = "$GITHUB_SHA" ] || refuse "run $replaces is a run at $run_head, not at this run's commit $GITHUB_SHA"
checkout=$(git rev-parse HEAD)
[ "$checkout" = "$GITHUB_SHA" ] || refuse "the checked-out commit $checkout is not this run's commit $GITHUB_SHA"

if ! artifacts=$(gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$replaces/artifacts?name=merge-group-work&per_page=100"); then
  refuse "the read of run $replaces's artifacts failed"
fi
records=$(jq -s -c '[.[].artifacts[] | select(.name == "merge-group-work" and (.expired | not))]' <<<"$artifacts")
count=$(jq length <<<"$records")
[ "$count" = 1 ] || refuse "run $replaces lists $count unexpired artifacts merge-group-work, and a replacement reads exactly one"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# The zip passes through gh_read as base64 text, since gh_read hands on its command's stdout as text.
if ! zip_text=$(gh_read bash -o pipefail -c 'gh api "$1" | base64 -w0' zip "$(jq -r '.[0].archive_download_url' <<<"$records")"); then
  refuse "the read of run $replaces's artifact merge-group-work failed"
fi
base64 -d <<<"$zip_text" > "$work/merge-group-work.zip"
if ! record=$(unzip -p "$work/merge-group-work.zip" merge-group-work.json 2> /dev/null) || [ -z "$record" ]; then
  refuse "run $replaces's artifact merge-group-work holds no merge-group-work.json"
fi
jq -e 'type == "object"' <<<"$record" > /dev/null 2>&1 || refuse "run $replaces's merge-group-work.json is no JSON object"
record_fields=$(jq -r '[.head_sha, .base_sha, .event_base_sha] | map(. // "" | tostring) | join("\u001f")' <<<"$record")
IFS=$'\x1f' read -r record_head base event_base <<<"$record_fields"
jq -e --arg head "$GITHUB_SHA" '.head_sha | type == "string" and . == $head' <<<"$record" > /dev/null ||
  refuse "the record's head_sha $record_head is not this run's commit $GITHUB_SHA as a JSON string"
jq -e --arg shape "$sha_shape" '.event_base_sha | type == "string" and test($shape)' <<<"$record" > /dev/null ||
  refuse "the record's event_base_sha $event_base is not 40 lower-case hexadecimal characters"
# Validate types before shell extraction can turn a number or another JSON value into text.
jq -e --arg shape "$sha_shape" '.base_sha == null or (.base_sha | type == "string" and test($shape))' \
  <<<"$record" > /dev/null ||
  refuse "the record's base_sha $base is not JSON null or 40 lower-case hexadecimal characters"
jq -e '(.changes.result | type == "string") and ((.changes.result == "success")
    == (.changes.outputs | type == "object" and all(.[]; type == "string")))' <<<"$record" > /dev/null ||
  refuse "the record's changes holds no result, or outputs other than an object of strings beside a success alone"
result=$(jq -r '.changes.result' <<<"$record")
source=$(jq -r '.base_source // ""' <<<"$record")
jq -e '.base_source | type == "string" and IN("changes-outputs", "changes-base", "none")' <<<"$record" > /dev/null ||
  refuse "the record's base_source is missing or unknown: $source"
jq -e 'has("base_sha") and
  (if .base_source == "none" then .base_sha == null and .changes.result != "success"
   else (.base_sha | type == "string") and
     ((.base_source == "changes-outputs") == (.changes.result == "success")) end)' <<<"$record" > /dev/null ||
  refuse "the record's base_source $source, base_sha and changes.result $result are inconsistent"

workflow=$(yq -o=json '.' .github/workflows/ci.yaml)
reading=$(python3 "$script_dir/workflow_paths.py" .github/workflows/ci.yaml)
changes_outputs=$(jq -c .outputs <<<"$reading")
router_names=$(jq -c .names <<<"$reading")
if [ "$JOB" = ci-ok ] || ! jq -e --arg job "$JOB" '.jobs | has($job)' <<<"$workflow" > /dev/null; then
  refuse "job $JOB is no job of ci.yaml a replacement may name: it names one job of ci.yaml other than ci-ok"
fi

if ! gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$replaces/jobs?filter=latest&per_page=100" \
  --jq '.jobs[]' > "$work/jobs.lines"; then
  refuse "the read of run $replaces's jobs failed"
fi
jq -s '.' "$work/jobs.lines" > "$work/jobs.json"
producers=$(yq -o=json '.' .github/wait-in-place-producers.yaml)
printf -v document '{"workflow": %s, "changes_outputs": %s, "producers": %s}' "$workflow" "$changes_outputs" "$producers"
# graph <jq argument>... <program>: the program run over the workflow and the producers file, with
# ci-job-graph.jq's functions.
graph() {
  jq -L "$script_dir" "${@:1:$#-1}" "include \"ci-job-graph\"; ${!#}" <<<"$document"
}
names=$(graph -r --slurpfile jobs "$work/jobs.json" --arg job "$JOB" \
  '. as $graph | $jobs[0][].name | select(. as $name | $graph | work_of($name) == $job)')
lost=''
while IFS= read -r name; do
  [ -n "$name" ] || continue
  [ "$JOB" != changes ] || jq -e --arg name "$name" 'index($name) != null' <<<"$router_names" > /dev/null || continue
  if ! line=$("$script_dir/ci-ok-replace.sh" classify "$work/jobs.json" "$name"); then
    refuse "ci-ok-replace.sh classify could not class $name, a job of run $replaces's work $JOB"
  fi
  [ "${line##*$'\t'}" != outside ] || lost=$name
done <<<"$names"
[ -n "$lost" ] ||
  refuse "job $JOB names no work run $replaces lost: no job of it is classed outside (cancelled from outside its run, or by a lost runner)"
[ "$JOB" = changes ] || [ "$result" = success ] ||
  refuse "the recorded changes ended $result, so only job=changes replaces the work of run $replaces"
[ "$JOB" != changes ] || [ "$result" != success ] ||
  refuse "the recorded changes ended success, so job=changes names no lost router"

# Explicit absence is the sole new-choice path. Reuse the group's existing base rule: the
# resolver fetches main once, pins main_sha, and deepens by that SHA, never by a later main.
# Its origin/main ref is therefore precisely that fetched snapshot, not a second live read.
if [ "$source" = none ]; then
  if ! base=$("$script_dir/edited-migrations-base.sh"); then
    refuse "could not resolve the canonical change base for lost changes of run $replaces"
  fi
  if ! snapshot=$(git rev-parse refs/remotes/origin/main) ||
    [[ ! $base =~ $sha_shape || ! $snapshot =~ $sha_shape ]]; then
    refuse "could not resolve the canonical base and fetched main snapshot as commit SHAs"
  fi
  # Record separately from the downloaded manifest. A failed local write or output write exposes
  # no replacement marker or work flag. Rename only the replacement's own completed choice.
  if ! choice=$(mktemp "${RUNNER_TEMP:?}/ci-replacement-choice.XXXXXX") ||
    ! jq -n --arg base "$base" --arg main "$snapshot" --arg head "$GITHUB_SHA" --arg run "$replaces" \
      '{base_sha: $base, main_sha: $main, head_sha: $head, replaces_run: $run}' > "$choice" ||
    ! mv "$choice" "$RUNNER_TEMP/ci-replacement-choice.json" ||
    ! put replacement_base "$base" || ! put replacement_main "$snapshot"; then
    refuse "could not record the canonical base and fetched main snapshot for run $replaces"
  fi
  echo "::notice title=ci replacement choice::base_sha=$base main_sha=$snapshot head_sha=$GITHUB_SHA replaces_run=$replaces"
  # Classification is shared with ci-ok, so request-only, pull-request-only and exempt jobs
  # cannot enter this set merely because their flags exist. Include every required step gate.
  classes=$(jq -f "$script_dir/ci-ok-classes.jq" <<<"$workflow")
  flags=$(graph -c 'flags')
  writes=$(graph -r --argjson classes "$classes" --argjson flags "$flags" '
    ($classes.selected_by | to_entries | map(select(.key | IN($classes.pull_request_only[]) | not)) | map(.value)) as $selected
    | ($classes.always_run + ($classes.selected_by | keys) - $classes.pull_request_only) as $required
    | ($selected + [step_gates($flags) | to_entries[] | select(any(.value[]; IN($required[]))) | .key])
    | unique[]')
  for flag in $writes; do put "$flag" true; done
  put matched_filters all
  put every_job true
fi

if [ "$JOB" != changes ]; then
  flags=$(graph -c 'flags')
  members=$(graph -c --arg job "$JOB" '[$job] + consumers($job)')
  # Each flag the `if:` of a member tests, and each step gate, written only where recorded true.
  writes=$(graph -r --argjson flags "$flags" --argjson members "$members" --argjson record "$record" '
    (step_gates($flags) | keys) as $gates
    | ([.workflow.jobs[$members[]] | .if | read_flags($flags)] | add // [] | unique) as $own
    | $own + $gates | unique | .[] | select($record.changes.outputs[.] == "true")')
  for flag in $writes; do
    put "$flag" true
  done
  put matched_filters "$(jq -r '.changes.outputs.matched_filters // ""' <<<"$record")"
  put requested_jobs "$members"
fi
put merge_group_base "$base"
put merge_group_event_base "$event_base"
echo "::notice title=ci replacement::accepted job=$(escaped "$JOB"), replacing run $replaces's lost $(escaped "$lost"), attempt $(escaped "$attempt"), over base $base (base_source=$source)"
