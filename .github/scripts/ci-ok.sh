#!/usr/bin/env bash
# ci-ok is one of the checks main's ruleset requires of ci.yaml's router, and this script is
# its verdict. `.github/workflows/ci.yaml#ci-ok` job runs it over `toJSON(needs)`, needing every job of the file
# but itself and those CI_OK_EXEMPT names, and fails when this script does, so the job's own
# check run carries the verdict — and a job's check run is in its run's own check suite, where a
# check run POSTed with POST /repos/.../check-runs joins the first suite at that commit, which is
# another workflow's as often as not (post-check-run.sh's header holds the measurement). It
# passes only when every job ALWAYS_RUN names succeeded: `changes`, which plans the run's
# requested targets into the shard, browser and lint jobs, and each of those jobs, since every job runs on
# every run and the remote cache, not a selection, decides which targets run again.
#
# A job that did not succeed fails ci-ok, and the error says which of skipped, cancelled, failure
# or absent it was, because they are not one fault. A skip means the job's `if:` did not admit the
# run, or a job it needs did not succeed (a `changes` that failed skips every job that needs it),
# and a verdict that accepted it would pass with nothing tested. A cancellation is the job cut off
# instead: its own `timeout-minutes` (a job its limit cut off reports `cancelled`, measured on
# probe run 41869007039), a cancelled run, a force-cancel, or a runner shutdown, so that error
# sends the author to the job's log and its limit rather than to its `if:`.
#
# A matrix job is judged by its entries. `toJSON(needs)` gives a matrix job one result for all of
# them, and a lost runner or a replacement is one entry's, so each job of NEEDS that this run's
# jobs list as entries, `<job> (<entry>)`, takes its result from them: each entry stands at its
# own listed conclusion, read as below, and the job passes when GitHub's count of a matrix over
# those results (`ended` in the program below) is a success. Each entry that fails it is named
# by its own name, and a job whose entries GitHub lists none of is judged by its result in
# NEEDS. The jobs are read once, and only when a job of NEEDS did not succeed or REPLACEMENTS
# holds a line, through runner-shutdown.sh's reader (its route of the run's latest attempt, or
# RUNNER_SHUTDOWN_JOBS); a read GitHub refused leaves every job at its result in NEEDS.
# why: .github/ci-notes/ci.md#a-matrix-job-is-judged-by-its-entries
#
# A lost runner is one cause GitHub reports as a `failure`: runner-shutdown.sh reads the job's
# record, failure annotations and log for the three forms of runner loss (CL8). A step allowed
# to fail concludes `success`, so its error annotations do not hide a later shutdown; a step
# that failed the job must itself have been ended by the shutdown. Such a job or entry is read
# here as cancelled, and its error names the shutdown and its remedy rather than the job's own
# log or its `timeout-minutes`: nothing the change did failed, and nothing in the job's own
# limits would have saved it. The verdict does not move — a job that did not succeed fails
# ci-ok whichever of the two it is — so the pull request still goes red, and what changes is who
# it sends the author to. A failure runner-shutdown.sh cannot read that way, a read GitHub
# refused among them, stays a failure.
#
# A re-run of only the failed jobs leaves no such skip: `gh run rerun <id> --failed` was
# measured twice on pull request #2734, and each re-run kept 30 of the run's 31 jobs, ran only
# the failed job again, and ci-ok passed both times. A merge_group run of ci.yaml is never
# re-run at all: every job of a re-run attempt of a merge-group run but the `ci-ok` and `pr-title`
# jobs skips, each held back by a term of its own `if:`, deliberately, because a group is tested
# once, and a pull request the queue removed is tested again when it is added again. Those two
# jobs run on such an attempt, because each is named for a required check and a skipped job's
# check run is a passing required check; a step of each fails the attempt before this script
# judges anything, so the run of skips it leaves never reaches this verdict.
#
# On a merge-group run, a job cancelled from outside its run, or ended by a lost runner, runs
# again in a replacement run, and ci.yaml's ci-ok job reads where each such job stands before this
# verdict (.github/actions/ci-ok-replace): the last wait of ci-ok-replace.sh leaves REPLACEMENTS,
# the stdout lines of its `verdict` mode, in $RUNNER_TEMP/ci-ok-replace/replacements, and, when the
# work `changes` was replaced, REPLACED_CHANGES, `{"result": …, "outputs": {…}}` of the completed
# replacement's `changes`, in $RUNNER_TEMP/ci-ok-replace/replaced-changes.json. With neither file
# the verdict is the one above. With REPLACED_CHANGES, `changes`' result and outputs in NEEDS are
# that file's. The lines a job or an entry takes are those whose name is its own or starts with
# `<its name> / `, and, for a job judged by its result in NEEDS, those of its entries too, as the
# replacement of a matrix this run listed no entry of names the replacement's entries. They
# decide its result in place of its own:
#   - a `no-replacement` line makes it a failure whose error names the cause
#     (.github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states);
#   - a `replacing` or `upload` line leaves it unfinished, a failure whose error names the
#     replacement that had not completed (WK21): a job that did not complete never counts as a
#     pass;
#   - a line of none of verdict's four shapes is no pass either, and neither are `changes` lines
#     that all say `replaced` with no REPLACED_CHANGES to give the replacement's plan, nor lines of
#     a job's entries when this run's jobs could not be read to judge its entries one by one;
#   - and only when every line says `replaced` is its result their conclusions, taken as GitHub
#     takes a matrix's entries (WK12), so a cancelled one fails it.
# A job or entry no line names is judged as above. ci-ok.sh reads no artifact and no replacement
# run.
# why: .github/ci-notes/ci-job-ci-ok.md#what-the-verdict-step-reads-beside-needs
#
# Its inputs, from the ci-ok job's step and from ci-ok-report.sh:
#   NEEDS          `changes`' result and outputs, as `toJSON(needs.changes)` gives them, and every
#                  other job's result, in the shape `toJSON(needs)` would give it.
#   EVENT          `github.event_name`: on a merge group the remedy for a runner shutdown is
#                  adding the pull request to the queue again, and elsewhere re-running the job.
#   ALWAYS_RUN     a JSON array of the jobs no `changes` output gates, `changes` among them:
#                  ci-ok-classes.sh reads it off ci.yaml's jobs, and check-workflow-files.sh (rule
#                  16) refuses a job of that file, but those CI_OK_EXEMPT names, whose `if:` tests
#                  an output of `changes`.
#   GH_TOKEN       the job's github.token, with `actions: read` and `checks: read`, for the jobs,
#                  annotations and logs runner-shutdown.sh reads.
#   GITHUB_REPOSITORY, GITHUB_RUN_ID, as Actions sets them: the run whose jobs are read.
#   RUNNER_SHUTDOWN_JOBS, RUNNER_SHUTDOWN_CACHE, optional: runner-shutdown.sh's shared jobs file
#                  and cache directory. A jobs file is read in place of the route.
#   REPORTING_JOB  optional, from ci-ok-report.sh: the listed name of the job whose report step
#                  runs this verdict while it runs. Its result is the one the jobs give it, and no
#                  failure of it is asked about, since its annotations and log are not final.
#   RUNNER_TEMP    optional, as Actions sets it: the directory REPLACEMENTS and REPLACED_CHANGES
#                  are read under (above). Only the ci-ok job of a merge-group run writes them;
#                  every other job's runner has neither file.
# A job of NEEDS that ALWAYS_RUN does not name fails (ci-ok does not know what to make of its
# result), and so does a job ALWAYS_RUN names that is absent from NEEDS. It prints every job's or
# entry's result, and an `::error::` for each failure naming the job or entry, its result and why.
#
# Run from anywhere:
#   NEEDS=... EVENT=... ALWAYS_RUN=... GH_TOKEN=... [RUNNER_TEMP=...] .github/scripts/ci-ok.sh
# ci.yaml's ci-ok job runs it over every job's result, and ci-ok-report.sh over the results it
# reads for the failing ci-ok it posts at once on a decided merge-group run; its tests are in
# ci-ok.test.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/runner-shutdown.sh
source "$script_dir/runner-shutdown.sh"
for input in NEEDS EVENT ALWAYS_RUN GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID; do
  if [ -z "${!input:-}" ]; then
    echo "::error::ci-ok.sh needs $input in its environment"
    exit 1
  fi
done
if ! jq -e 'type == "object"' <<<"$NEEDS" >/dev/null 2>&1; then
  echo "::error::NEEDS is not a JSON object: $NEEDS"
  exit 1
fi
if ! jq -e 'type == "array" and all(.[]; type == "string") and any(. == "changes")' \
  <<<"$ALWAYS_RUN" >/dev/null 2>&1; then
  echo "::error::ALWAYS_RUN is not a JSON array of job names naming changes, which plans every other job's targets: $ALWAYS_RUN"
  exit 1
fi

# REPLACEMENTS and REPLACED_CHANGES (the header). With neither file, NEEDS stays as it came.
replace_dir=${RUNNER_TEMP:+$RUNNER_TEMP/ci-ok-replace}
replaced_changes_read=false
if [ -n "$replace_dir" ] && [ -e "$replace_dir/replaced-changes.json" ]; then
  if ! replaced_changes=$(jq -c -s 'if length == 1 and (.[0] | type == "object" and (.result | type) == "string"
      and (.outputs | type) == "object") then .[0] else error("not one object") end' \
      "$replace_dir/replaced-changes.json" 2>/dev/null); then
    echo "::error::$replace_dir/replaced-changes.json is not one JSON object of the replaced changes' result and outputs, so ci-ok cannot read the replacement's plan"
    exit 1
  fi
  NEEDS=$(jq -c --argjson changes "$replaced_changes" '.changes = {result: $changes.result, outputs: $changes.outputs}' <<<"$NEEDS")
  replaced_changes_read=true
fi
replacements_file=/dev/null
if [ -n "$replace_dir" ] && [ -e "$replace_dir/replacements" ]; then
  replacements_file=$replace_dir/replacements
fi

# This run's jobs (the header): read once, through runner-shutdown.sh's reader, which warns of a
# refusal itself, and handed to its lost-runner reading below as RUNNER_SHUTDOWN_JOBS, so that
# reading makes no second read. listed.json holds them, or `null` when they were not read; jq
# takes both files from disk, since a run's jobs outgrow what one argument may hold.
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
echo null > "$scratch/listed.json"
jobs_read=false
if [ -n "$(tr -d '\n' < "$replacements_file")" ] || ! jq -e 'all(.[]; .result == "success")' <<<"$NEEDS" >/dev/null; then
  if _runner_shutdown_jobs > "$scratch/jobs.json"; then
    cp "$scratch/jobs.json" "$scratch/listed.json"
    jobs_read=true
    export RUNNER_SHUTDOWN_JOBS=$scratch/jobs.json
  else
    echo "::warning::ci-ok.sh could not read this run's jobs, so it judges each job by its result in NEEDS and none by its entries"
  fi
fi

# The units the verdict judges, job by job: each job ALWAYS_RUN names that NEEDS lacks, as
# `absent`, then each job of NEEDS in its order. A job with entries in this run's jobs is its
# entries (and its listing under its bare name, should GitHub list one beside them), each at its
# listed conclusion, or its status while it has none; every other job is itself, at its result in
# NEEDS. Each unit that lines of REPLACEMENTS name gets `replacement`: `result`, the result those
# lines give it; `runs`, the replacement runs a `replaced` line names; and `errors`, each reason
# its lines make it no pass (the header).
read -r -d '' plan_program <<'JQ' || true
# GitHub's result of a matrix, or of a caller, from the conclusions of its jobs (an array): one
# that ended in any way but success, skipped or cancelled fails it, else a cancelled one cancels
# it, else one success passes it, and only jobs that were all skipped skip it.
def ended:
  if any(. == "success" or . == "skipped" or . == "cancelled" | not) then "failure"
  elif any(. == "cancelled") then "cancelled"
  elif any(. == "success") then "success"
  else "skipped" end;
# Whether a listed job or line (an object with a `name`) is $name's own: its name, or one of the
# jobs a called workflow lists as `<name> / <job>`.
def of_job($name): .name == $name or (.name | startswith($name + " / "));
def entry_of($job): .name | startswith($job + " (");
# A line of one of verdict's four shapes, with every field filled.
def readable:
  all(.fields[]; . != "")
  and (.fields | length) == (if .state == "replaced" then 2
                             elif .state == "no-replacement" or .state == "replacing" or .state == "upload" then 1
                             else -1 end);
def unfinished:
  if .state == "upload" then "the record of its group in \(.fields[0]) was not uploaded, so no replacement run of it was dispatched"
  elif .fields[0] == "pending" then "GitHub accepted the dispatch of its replacement run, and no listed run answered that dispatch"
  else "its replacement run \(.fields[0]) had not completed" end;
# The input is a unit {name, raw, lines}; it gains `replacement` when it has lines, and
# $entries_unread is whether its lines name entries this verdict could not list.
def replaced($entries_unread):
  .name as $unit | .lines as $mine
  | if $mine == [] then del(.lines) else
      ([$mine[] | select(readable and .state == "no-replacement") | .fields[0]] | unique) as $causes
      | ([$mine[] | select(readable and (.state == "replacing" or .state == "upload")) | unfinished] | unique) as $unfinished
      | [$mine[] | select(readable | not) | .parts | tojson] as $unread
      | ([$mine[] | select(readable and .state == "replaced") | .fields[1]] | unique) as $runs
      | [(select($causes != [])
          | "\($unit) is a failure of this group, and no replacement run will judge it: \($causes | join("; "))"),
         (select($unfinished != [])
          | "\($unit) had not ended when this verdict was reached: \($unfinished | join("; ")); a job that did not complete never counts as a pass"),
         (select($unread != [])
          | "\($unit) has a line of ci-ok-replace.sh's verdict that ci-ok.sh cannot read, \($unread | join(" and ")), so it is no pass"),
         (select($entries_unread)
          | "\($unit) has lines of ci-ok-replace.sh's verdict for its entries, and ci-ok.sh could not read this run's jobs to judge its entries one by one, so it is no pass"),
         (select($unit == "changes" and ($outputs_read | not) and $causes == [] and $unfinished == [] and $unread == [])
          | "changes takes its result from replacement run \($runs | join(" and ")), and no replaced-changes.json gives that run's outputs, so the replacement's plan is unknown and changes is no pass")
        ] as $errors
      | del(.lines)
      | .replacement = {runs: $runs, errors: $errors,
          result: (if $errors != [] then "failure" else [$mine[].fields[0]] | ended end)}
    end;
[$text | split("\n")[] | select(. != "") | split("\t")
 | {parts: ., name: .[0], state: .[1], fields: .[2:]}] as $lines
| . as $needs
| $listed_file[0] as $jobs
| ($jobs // []) as $listed
| ($always[] | select(. as $job | $needs | has($job) | not) | {job: ., units: [{name: ., raw: "absent"}]}),
  ($needs | to_entries[] | .key as $job
   | if any($listed[]; entry_of($job)) then
       {job: $job, units: [$listed[] | select(.name == $job or entry_of($job))
         | . as $entry
         | {name, raw: (if .status == "completed" then .conclusion // "absent" else .status end),
            lines: [$lines[] | select(of_job($entry.name))]}
         | replaced(false)]}
     else
       [$lines[] | select(of_job($job) or entry_of($job))] as $mine
       | {job: $job, units: [{name: $job, raw: (.value.result // "absent"), lines: $mine}
           | replaced($jobs == null and any($mine[]; entry_of($job)))]}
     end)
JQ
plan=$(jq -c --slurpfile listed_file "$scratch/listed.json" --rawfile text "$replacements_file" \
  --argjson outputs_read "$replaced_changes_read" --argjson always "$ALWAYS_RUN" \
  "$plan_program" <<<"$NEEDS")

# runner_shutdown_kills reads the shared lost-runner forms (CL8) from this run's jobs,
# annotations and logs, for each unit that ended `failure` and that no line of REPLACEMENTS gives
# a result, but the reporting job's own. The program below reads each unit it names as cancelled.
# A refused read leaves the list empty, with that script's warning in the log, so every failure
# stands; with no jobs read there is nothing to ask about.
mapfile -t failed < <(jq -r --arg reporting "${REPORTING_JOB:-}" \
  '.units[] | select(.raw == "failure" and .replacement == null and .name != $reporting) | .name' <<<"$plan")
shutdown='[]'
if [ "$jobs_read" = true ] && [ "${#failed[@]}" -gt 0 ] && killed_jobs=$(runner_shutdown_kills "${failed[@]}"); then
  shutdown=$(jq -R -s 'split("\n") | map(select(. != ""))' <<<"$killed_jobs")
fi

# One row per line, tab-separated: `info` and the line to print, or `error` and the ::error::
# text. Each unit is printed in the plan's order. A unit $shutdown names ended `failure` only
# because its runner was shut down, so `result` reads it as cancelled. A unit with a
# `replacement` takes its result from it, its line names where that result came from, and where
# its lines make it no pass their errors stand in place of its class's. A job passes when
# `ended` over its units' results is a success; when it is not, each unit that did not succeed
# fails it, but a skipped one beside a unit that succeeded, which GitHub's count does not fail.
# `cut_off` is why a unit that did not succeed failed: the causes those results carry are not
# one fault.
read -r -d '' program <<'JQ' || true
def ended:
  if any(. == "success" or . == "skipped" or . == "cancelled" | not) then "failure"
  elif any(. == "cancelled") then "cancelled"
  elif any(. == "success") then "success"
  else "skipped" end;
def killed($unit): $shutdown | any(. == $unit);
def result:
  if .replacement != null then .replacement.result
  elif .raw == "failure" and killed(.name) then "cancelled" else .raw end;
def cut_off($unit; $result):
  if $result == "skipped" then
    "a skip here means the job's if: did not admit the run, or a job it needs did not succeed"
  elif $result == "cancelled" then
    if killed($unit) then
      "a runner shutdown cut this one off: GitHub recorded a lost runner rather than this change breaking anything, and \(if $event == "merge_group" then "adding the pull request to the merge queue again is the whole of the remedy: ci.yaml's \"Refuse a re-run attempt of a merge-group run\" step fails ci-ok on every attempt above the first, so re-running this run cannot pass" else "re-running the job is the whole of the remedy" end)"
    else
      "a cancellation here is the job cut off — its own timeout-minutes, a cancelled run or a force-cancel — so the job's log and its timeout-minutes say which"
    end
  elif $result == "failure" then
    "this one failed: its log says what broke"
  elif $result == "absent" then
    "the ci-ok job's toJSON(needs) and ci-ok-report.sh both give every job ALWAYS_RUN names a result, so this is a defect of whichever of them built NEEDS, or of ci-ok's needs:"
  else
    "a \($result) is no conclusion at all, so this verdict was reached before the job ended"
  end;
.job as $job
| ($always | any(. == $job)) as $held
| [.units[] | . + {result: result}] as $units
| ([$units[].result] | ended) as $ended
| $units[]
| .name as $unit | .result as $result
| (.replacement != null and .replacement.errors != []) as $blocked
| (if .replacement == null then ""
   elif $blocked then "no replacement run gave it a result"
   else "the result of replacement run \(.replacement.runs | join(" and "))" end) as $via
| if $held then
    ["info", "\($unit): \($result)\(if $via == "" then "" else " (\($via))" end)"],
    if $blocked then (.replacement.errors[] | ["error", .])
    elif $ended != "success" and $result != "success" and ($result != "skipped" or $ended == "skipped") then
      ["error", "\($unit) ended \($result); every job runs on every run, so ci-ok passes only when it succeeded, and \(cut_off($unit; $result))"]
    else empty end
  else
    ["info", "\($unit): \($result) (not a job ci-ok holds to success\(if $via == "" then "" else "; \($via)" end))"],
    ["error", "\($unit) ended \($result), and ci-ok does not know what to make of it; leave every output of changes out of its if:, since every job runs on every run, or name it in CI_OK_EXEMPT when it is outside ci-ok's accounting"],
    (select($blocked) | .replacement.errors[] | ["error", .])
  end
| @tsv
JQ
rows=$(jq -r --arg event "$EVENT" --argjson always "$ALWAYS_RUN" --argjson shutdown "$shutdown" \
  "$program" <<<"$plan")

errors=()
while IFS=$'\t' read -r level text; do
  case $level in
    info) echo "$text" ;;
    error) errors+=("$text") ;;
  esac
done <<<"$rows"

if [ "${#errors[@]}" -gt 0 ]; then
  for error in "${errors[@]}"; do
    echo "::error::$error"
  done
  exit 1
fi
# The pass line names the jobs it held to success, as the errors above name theirs: ALWAYS_RUN in
# the file's order, "a, b and c".
always_run_text=$(jq -r 'if length > 1 then (.[:-1] | join(", ")) + " and " + .[-1] else .[0] end' <<<"$ALWAYS_RUN")
echo "$always_run_text succeeded"
