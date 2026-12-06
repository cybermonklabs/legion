#!/usr/bin/env bash
# ci-ok is one of the checks main's ruleset requires of ci.yaml's router, and this script is
# its verdict. `.github/workflows/ci.yaml#ci-ok` job runs it over `toJSON(needs)`, needing every job of the file
# but itself and those CI_OK_EXEMPT names, and fails when this script does, so the job's own
# check run carries the verdict — and a job's check run is in its run's own check suite, where a
# check run POSTed with POST /repos/.../check-runs joins the first suite at that commit, which is
# another workflow's as often as not (post-check-run.sh's header holds the measurement). It
# passes only when `changes` succeeded (it selected the jobs from this head's diff), every job
# ALWAYS_RUN names succeeded (each of those runs on every change), every job `changes` selected
# succeeded, and every job it did not select succeeded or was skipped.
#
# A request is judged apart: a `workflow_dispatch` that names one job in its `job` input, which
# the `changes` job's scope step (ci-scope.sh) accepts or refuses. On a request `changes`
# publishes `requested_jobs`, the requested job and the jobs it starts beside it as a JSON list,
# the requested job first, or `[]` beside the `refusal` it names. The verdict then passes only when
# `changes` succeeded and names no refusal, every job of that list that ci-ok needs succeeded, and
# every other job ci-ok needs was skipped, lint and priority-conflicts among them, which run on
# every change but a request that does not name them; ALWAYS_RUN and SELECTED_BY judge nothing
# there. A job of the list that ci-ok does not need, one CI_OK_EXEMPT names, gets no row: its own
# check run carries its result, and the pass line says so. Every other dispatch, of main and the
# release comparison, publishes no `requested_jobs` and is judged as every other run is, once its
# `changes` succeeded. So is the merge queue's replacement run (ci-replacement.sh): one of a job
# `job=<id>` publishes that job and its consumers in `requested_jobs` and is judged as a request,
# and one of `changes` publishes none and is judged by its outputs, as the merge group's own run
# is, the pull-request-only jobs unselected since EVENT is no pull_request, and the
# merge-group-only ones unselected too, since EVENT is no merge_group: such a job, which the
# replacement runs as the group's run does, must succeed or be skipped there, and the group's own
# verdict, which takes the replacement's results, holds it to success.
#
# A skip run is judged apart from every other, before anything else: a pull_request run whose
# `changes` published `same_head_run`, the id of another run of the pull request at this head that
# does or did this run's work (ci-pull-request-runs.sh same-head). It starts no work job, so its own
# jobs say nothing of the head; its verdict is that run's: it passes only when the `ci-ok` job of
# that run's latest attempt, read through the jobs API, completed `success`, and fails naming that
# run when that ci-ok ended otherwise, has not completed, or the read is refused at every attempt
# (.github/ci-notes/ci-job-ci-ok.md#a-skip-runs-verdict).
#
# A dispatch whose `changes` did not succeed is judged apart from both, whatever it asked for: a
# request, a refusal, the dispatch of main, the release comparison, and a dispatch whose `changes`
# published no outputs at all, from a lost runner or a job setup that failed. On a dispatch every
# work job's `if:` needs `changes` to succeed: it carries the dispatch term
# `(github.event_name != 'workflow_dispatch' || needs.changes.result == 'success')`, or its variant
# with the job's own id, or no status function, so GitHub's implicit `success()` holds it back
# (.github/ci-notes/ci.md#the-fail-open-jobs-and-what-they-buy-while-changes-is-broken). So there
# every work job skips by design, and its skip is the dispatch term's, not the filter's: neither a
# fault of the job nor a disagreement between its `if:` and `changes`. The `changes` row fails the
# verdict and says why, as on every run, and one line after it says that such a dispatch starts no
# work job, so ci-ok names none that was skipped for it: a job skipped there gets no row at all,
# neither a line nor an error, since any row of it would point the author at a cause the job does
# not have. A job that ended anything else started where the dispatch term holds every job back,
# so it gets its row and fails the verdict, naming the job. Neither the request's list nor
# ALWAYS_RUN and SELECTED_BY judge a job there that has a result; a job absent from NEEDS is
# judged as on a run whose `changes` succeeded, which turns on whether `changes` published
# `requested_jobs` (below).
#
# A selected job must succeed: skipped, cancelled or absent fails, and the error says which of
# the three it was, because they are not one fault. A skip means the job's `if:` did not admit
# the run although `changes` chose it — the two disagree, and whoever meets the failure has one
# of them to fix — and a verdict that accepted it would pass with nothing tested. That holds on
# every run but a dispatch whose `changes` did not succeed (above), where every work job's `if:`
# needs `changes` to succeed, so a skip there is the dispatch term's, not the filter's, and the
# verdict names `changes` alone. A cancellation is the job cut off instead: its own
# `timeout-minutes` (a job its limit cut off reports `cancelled`, measured on probe run
# 41869007039), a cancelled run, a force-cancel, or a runner shutdown, none of them the filter's
# doing, so that error sends the author to the job's log and its limit rather than to its `if:`.
#
# A lost runner is one cause GitHub reports as a `failure`: runner-shutdown.sh reads the job's
# record, failure annotations and log for the three forms of runner loss (CL8). A step allowed
# to fail concludes `success`, so its error annotations do not hide a later shutdown; a step
# that failed the job must itself have been ended by the shutdown. Where a job is read as
# cancelled and `changes` selected it, its error names the shutdown and its remedy rather than
# the job's own log or its `timeout-minutes`. The verdict's other branches
# print the sentence each of them always prints, naming the result — now `cancelled` — and no
# shutdown: `changes`, which selects the jobs from this head's diff; a job ALWAYS_RUN names,
# which runs on every change; a job `changes` did not select, which must succeed or be skipped;
# and a job in none of ci-ok's five classes, which it does not know what selects. The verdict
# does not move — a selected job that did not succeed fails ci-ok whichever of the two it is —
# so the pull request still goes red, and what changes is who it sends the author to. A failure
# runner-shutdown.sh cannot read that way, a read GitHub refused among them, stays a failure.
#
# A re-run of only the failed jobs leaves no such skip: `gh run rerun <id> --failed` was
# measured twice on pull request #2734, and each re-run kept 30 of the run's 31 jobs, ran only
# the failed job again, and ci-ok passed both times. A merge_group run of ci.yaml is never
# re-run at all: every job of a re-run attempt of a merge-group run but the `ci-ok` and `pr-title`
# jobs skips, each held back by a term of its own `if:`, deliberately, because a group is tested
# once, and a pull request the queue removed is tested again when it is added again
# (.github/ci-notes/ci.md#what-the-changes-job-selects-and-the-two-terms-each-job-carries says
# which term). Those two jobs run on such an attempt, because each is named for a required check and
# a skipped job's check run is a passing required check; a step of each fails the attempt before
# this script judges anything, so the run of skips it leaves never reaches this verdict.
#
# On a merge-group run, a job cancelled from outside its run, or ended by a lost runner, runs
# again in a replacement run, and ci.yaml's ci-ok job reads where each such job stands before this
# verdict (.github/actions/ci-ok-replace): the last wait of ci-ok-replace.sh leaves REPLACEMENTS,
# the stdout lines of its `verdict` mode, in $RUNNER_TEMP/ci-ok-replace/replacements, and, when the
# work `changes` was replaced, REPLACED_CHANGES, `{"result": …, "outputs": {…}}` of the completed
# replacement's `changes`, in $RUNNER_TEMP/ci-ok-replace/replaced-changes.json. With neither file
# the verdict is the one above. With REPLACED_CHANGES, `changes`' result and outputs in NEEDS are
# that file's, so the selection is the replacement's. For each job of NEEDS, the lines whose name
# is the job or starts with `<job> / ` (a called workflow's jobs reach ci-ok under their caller's
# name) decide its result in place of NEEDS:
#   - a `no-replacement` line makes it a failure whose error names the cause
#     (.github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states);
#   - a `replacing` or `upload` line leaves it unfinished, a failure whose error names the
#     replacement that had not completed (WK21): a job that did not complete never counts as a
#     pass;
#   - a line of none of verdict's four shapes is no pass either, and neither are `changes` lines
#     that all say `replaced` with no REPLACED_CHANGES to give the replacement's selection;
#   - and only when every line of the job says `replaced` is its result their conclusions, taken
#     as `.github/scripts/ci-ok.jq#ended` takes a caller's jobs (WK12), so a cancelled one fails the job.
# A job no line names is judged as above. ci-ok.sh reads no artifact and no replacement run.
#
# Its inputs, from the ci-ok job's step and from ci-ok-report.sh:
#   NEEDS              `changes`' result and outputs, as `toJSON(needs.changes)` gives them, and
#                      every other job's result, in the shape `toJSON(needs)` would give it. One
#                      of those outputs, `filter_verdicts`, is the paths filter's own answer for
#                      every filter rather than a gate on a job: it is how a job a pull request
#                      held back is told from one its paths never selected (ci-ok.jq). Two more
#                      are written on a request alone: `requested_jobs`, whose presence turns the
#                      request's judgement on (above), and `refusal`; and one on a skip run alone,
#                      `same_head_run` (above).
#   EVENT              `github.event_name`.
#   SELECTED_BY        a JSON object mapping every job but those ALWAYS_RUN names to the
#                      `changes` output its `if:` tests; the job is selected when that output is
#                      'true' (ci-ok.jq). ci-ok-classes.sh reads it off ci.yaml's jobs.
#   PULL_REQUEST_ONLY  a JSON array of the SELECTED_BY jobs whose `if:` also admits only
#                      pull_request: one is selected only when EVENT is pull_request too.
#                      ci-ok-classes.sh reads it off ci.yaml's jobs.
#   MERGE_GROUP_ONLY   a JSON array of the SELECTED_BY jobs whose `if:` also admits only
#                      merge_group: one is selected only when EVENT is merge_group too.
#                      ci-ok-classes.sh reads it off ci.yaml's jobs. No pull request runs such a
#                      job, so none holds it back, and its skip there gets no not-run line.
#                      (A job an event must hold back in any other way needs no list: `changes`
#                      sets its output false there, as it does
#                      for the slow suites on every pull-request push, whose skip this verdict
#                      accepts and whose line says the pull request held it back.)
#   REQUEST_ONLY       a JSON object mapping each job that starts only on a request naming it
#                      (its `if:` holds the request term with its own id) to the `changes` output
#                      its `if:` tests, or null: on a request it is judged as any job is, through
#                      requested_jobs; on any other run it never starts, so it is never selected,
#                      whatever its output, and must be skipped (`.github/scripts/ci-ok.jq#request_only`), and one a
#                      pull request's paths selected gets the not-run line below, naming the request
#                      that runs it and no merge queue. ci-ok-classes.sh reads it off ci.yaml's jobs
#                      too; a job ci-ok does not need, one CI_OK_EXEMPT names, gets no row.
#   ALWAYS_RUN         a JSON array of the jobs no `changes` output gates, `changes` among them:
#                      each runs on every change, so ci-ok passes only when it succeeded, and a
#                      skip, a cancellation or an absence fails. ci-ok-classes.sh reads it off
#                      ci.yaml's jobs too, and check-ci-filters.sh holds every job of that file but
#                      those CI_OK_EXEMPT names to exactly one of the five classes.
#   GH_TOKEN           the job's github.token, with `actions: read` and `checks: read`, for the
#                      jobs, annotations and logs runner-shutdown.sh reads, and for a skip run's
#                      read of the jobs of the run whose verdict it takes.
#   GITHUB_REPOSITORY, GITHUB_RUN_ID, as Actions sets them: the run whose jobs are read.
#   RUNNER_SHUTDOWN_JOBS, RUNNER_SHUTDOWN_CACHE, optional: runner-shutdown.sh's shared jobs file
#                      and cache directory.
#   RUNNER_TEMP        optional, as Actions sets it: the directory REPLACEMENTS and
#                      REPLACED_CHANGES are read under (above). Only the ci-ok job of a merge-group
#                      run writes them; every other job's runner has neither file.
#   GITHUB_STEP_SUMMARY, optional, as Actions sets it: the job summary the not-run list goes to.
# Where `changes` published no `requested_jobs`, the classes judge the run: a job of NEEDS that
# neither ALWAYS_RUN, SELECTED_BY nor REQUEST_ONLY names fails (ci-ok does not know what to make of
# its result), and so does a job ALWAYS_RUN or SELECTED_BY names that is absent from NEEDS, as the
# defect of whatever built NEEDS. Where it published `requested_jobs`, the request's list judges the run
# and the classes judge nothing: each job NEEDS holds but `changes` is judged as requested or
# not, whatever its class, and only the jobs NEEDS holds get a row, so a job either class names
# that NEEDS lacks gets none and fails nothing. On a dispatch whose `changes` did not succeed,
# each job that has a result is judged as above first, in either mode. Each job's line gives its
# result and, on a request, whether the request named it, or, outside a request, for a
# SELECTED_BY job, whether `changes` selected it and why; a job skipped on such a dispatch gets
# no line. Each failure gets an `::error::` naming the job, its result and why.
#
# A job its paths selected and a pull request held back (`.github/scripts/ci-ok.jq#gated`) did not run at this
# head, and the verdict accepts its skip as it accepts any job changes did not select. Its own
# line reads `<job>: skipped (...)` among the jobs that ran, and the pass line says every job
# changes selected succeeded, so a reader of a green ci-ok could take it for a job that passed.
# So after the verdict, pass or fail, each such job gets a line of its own, `not run at this head:
# <job> (selected by paths, held back on a pull request; the merge queue runs the suites its own
# generator selects against its own base, which may be fewer than this head's selection, and
# `gh workflow run ci.yaml --ref <branch> -f job=<job> -f pull-request=<n> -f head-sha=<sha>
# -f issue=<key> -f check=<id>` runs it here only for a check that names it)`, or, for a
# REQUEST_ONLY job, which no merge queue runs, `... held back on a pull request; only a request
# naming it starts it, never the merge queue, and `gh workflow run ...` runs it here only for a
# check that names it)`, naming the job's
# own id in the request that runs it, the job summary lists those lines apart from the jobs that
# ran and passed, and one notice annotation carries them all, which GitHub shows on the pull
# request's checks, so the pull request's page says what a green ci-ok did not run. No job runs in
# part: each runs all its steps wherever it runs, or its own output skips it, so a success is the
# whole job's. A run that held nothing back writes no summary and no notice: only a pull request
# can hold a job back, so a request and ci-ok-report.sh's merge-group calls, inside other jobs,
# never write one.
#
# Run from anywhere:
#   NEEDS=... EVENT=... SELECTED_BY=... PULL_REQUEST_ONLY=... MERGE_GROUP_ONLY=... REQUEST_ONLY=... \
#     ALWAYS_RUN=... GH_TOKEN=... [RUNNER_TEMP=...] .github/scripts/ci-ok.sh
# ci.yaml's ci-ok job runs it over every job's result, and ci-ok-report.sh over the results it
# reads for the failing ci-ok it posts at once on a decided merge-group run; its tests are in
# ci-ok.test.sh, which ci.yaml's test job runs.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/runner-shutdown.sh
source "$script_dir/runner-shutdown.sh"
for input in NEEDS EVENT SELECTED_BY PULL_REQUEST_ONLY MERGE_GROUP_ONLY REQUEST_ONLY ALWAYS_RUN GH_TOKEN \
  GITHUB_REPOSITORY GITHUB_RUN_ID; do
  if [ -z "${!input:-}" ]; then
    echo "::error::ci-ok.sh needs $input in its environment"
    exit 1
  fi
done
if ! jq -e 'type == "object"' <<<"$NEEDS" >/dev/null 2>&1; then
  echo "::error::NEEDS is not a JSON object: $NEEDS"
  exit 1
fi
if ! jq -e 'type == "object" and all(.[]; type == "string")' <<<"$SELECTED_BY" >/dev/null 2>&1; then
  echo "::error::SELECTED_BY is not a JSON object of job to output name: $SELECTED_BY"
  exit 1
fi
for list in PULL_REQUEST_ONLY MERGE_GROUP_ONLY; do
  if ! jq -e --argjson map "$SELECTED_BY" 'type == "array" and all(.[]; type == "string" and (. as $job | $map | has($job)))' \
    <<<"${!list}" >/dev/null 2>&1; then
    echo "::error::$list is not a JSON array of jobs SELECTED_BY names: ${!list}"
    exit 1
  fi
done
if ! jq -e 'type == "object" and all(.[]; type == "string" or . == null)' <<<"$REQUEST_ONLY" >/dev/null 2>&1; then
  echo "::error::REQUEST_ONLY is not a JSON object of job to output name or null: $REQUEST_ONLY"
  exit 1
fi
if ! jq -e 'type == "array" and all(.[]; type == "string") and any(. == "changes")' \
  <<<"$ALWAYS_RUN" >/dev/null 2>&1; then
  echo "::error::ALWAYS_RUN is not a JSON array of job names naming changes, whose outputs every other job is judged by: $ALWAYS_RUN"
  exit 1
fi

# A skip run takes the verdict of the run whose work it found (the header says why).
same_head_run=$(jq -r '.changes.outputs.same_head_run // ""' <<<"$NEEDS")
if [ -n "$same_head_run" ]; then
  if ! [[ $same_head_run =~ ^[1-9][0-9]*$ ]]; then
    echo "::error::needs.changes.outputs.same_head_run is '$same_head_run', which is no run id"
    exit 1
  fi
  if ! verdict=$(gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$same_head_run/jobs?filter=latest&per_page=100" \
    --jq '.jobs[] | select(.name == "ci-ok") | "\(.status) \(.conclusion // "")"'); then
    echo "::error::GitHub refused the read of run $same_head_run's jobs at every attempt, so this skip run has no verdict of run $same_head_run, whose work it found at this head, to take"
    exit 1
  fi
  read -r status conclusion <<<"$verdict"
  if [ "${status:-}" != completed ]; then
    echo "::error::the ci-ok of run $same_head_run, whose work this skip run found at this head, has not completed (${status:-not started}), so this run has no verdict to take; run $same_head_run's own ci-ok gives the head's"
    exit 1
  fi
  if [ "$conclusion" != success ]; then
    echo "::error::the ci-ok of run $same_head_run, whose work this skip run found at this head, ended $conclusion, and this run takes its verdict"
    exit 1
  fi
  echo "this run started no work job: run $same_head_run did this head's work, and its ci-ok ended success"
  exit 0
fi

# REPLACEMENTS and REPLACED_CHANGES (the header). With neither file, NEEDS stays as it came.
replace_dir=${RUNNER_TEMP:+$RUNNER_TEMP/ci-ok-replace}
replaced_changes_read=false
if [ -n "$replace_dir" ] && [ -e "$replace_dir/replaced-changes.json" ]; then
  if ! replaced_changes=$(jq -c -s 'if length == 1 and (.[0] | type == "object" and (.result | type) == "string"
      and (.outputs | type) == "object") then .[0] else error("not one object") end' \
      "$replace_dir/replaced-changes.json" 2>/dev/null); then
    echo "::error::$replace_dir/replaced-changes.json is not one JSON object of the replaced changes' result and outputs, so ci-ok cannot read the replacement's selection"
    exit 1
  fi
  NEEDS=$(jq -c --argjson changes "$replaced_changes" '.changes = {result: $changes.result, outputs: $changes.outputs}' <<<"$NEEDS")
  replaced_changes_read=true
fi
replacements=
if [ -n "$replace_dir" ] && [ -e "$replace_dir/replacements" ]; then
  replacements=$(<"$replace_dir/replacements")
fi

# Each job of NEEDS that lines of REPLACEMENTS name gets `replacement`: `result`, the result those
# lines give it; `runs`, the replacement runs a `replaced` line names; and `errors`, each reason
# its lines make it no pass (the header). `ended` (ci-ok.jq) is a caller's result from its jobs.
# A job no line names gets no `replacement`, and keeps its result from NEEDS.
read -r -d '' apply <<'JQ' || true
include "ci-ok";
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
[$text | split("\n")[] | select(. != "") | split("\t")
 | {parts: ., name: .[0], state: .[1], fields: .[2:]}] as $lines
| with_entries(.key as $job
  | [$lines[] | select(of_job($job))] as $mine
  | if $mine == [] then . else
      ([$mine[] | select(readable and .state == "no-replacement") | .fields[0]] | unique) as $causes
      | ([$mine[] | select(readable and (.state == "replacing" or .state == "upload")) | unfinished] | unique) as $unfinished
      | [$mine[] | select(readable | not) | .parts | tojson] as $unread
      | ([$mine[] | select(readable and .state == "replaced") | .fields[1]] | unique) as $runs
      | [(select($causes != [])
          | "\($job) is a failure of this group, and no replacement run will judge it: \($causes | join("; "))"),
         (select($unfinished != [])
          | "\($job) had not ended when this verdict was reached: \($unfinished | join("; ")); a job that did not complete never counts as a pass"),
         (select($unread != [])
          | "\($job) has a line of ci-ok-replace.sh's verdict that ci-ok.sh cannot read, \($unread | join(" and ")), so it is no pass"),
         (select($job == "changes" and ($outputs_read | not) and $causes == [] and $unfinished == [] and $unread == [])
          | "changes takes its result from replacement run \($runs | join(" and ")), and no replaced-changes.json gives that run's outputs, so the replacement's selection is unknown and changes is no pass")
        ] as $errors
      | .value.replacement = {runs: $runs, errors: $errors,
          result: (if $errors != [] then "failure" else [$mine[].fields[0]] | ended end)}
    end)
JQ
NEEDS=$(jq -L "$script_dir" -c --arg text "$replacements" --argjson outputs_read "$replaced_changes_read" "$apply" <<<"$NEEDS")

# runner_shutdown_kills reads the shared lost-runner forms (CL8) from this run's jobs,
# annotations and logs. The program below reads each job it names as cancelled. A refused read
# leaves the list empty, with that script's warning in the log, so every failure stands. A job
# whose result REPLACEMENTS gives is not asked about.
mapfile -t failed < <(jq -r 'to_entries[] | select(.value.result == "failure" and .value.replacement == null) | .key' <<<"$NEEDS")
shutdown='[]'
if [ "${#failed[@]}" -gt 0 ] && killed_jobs=$(runner_shutdown_kills "${failed[@]}"); then
  shutdown=$(jq -R -s 'split("\n") | map(select(. != ""))' <<<"$killed_jobs")
fi

# One row per line, tab-separated: `info` and the line to print, `error` and the ::error:: text,
# `passed` and a job that ended `success`, `not_run` and the line naming a job a pull request
# held back, or `pass` and a request's pass line. The header says how each mode is judged: where
# `changes` published no `requested_jobs`, the rows follow NEEDS order, after each ALWAYS_RUN job
# NEEDS lacks and before each SELECTED_BY job it lacks, and on a request only NEEDS gets rows. A
# job $shutdown names ended `failure` only because its runner was shut down, so `result` reads it
# as cancelled. A job with a `replacement` takes its result from it, its line names where that
# result came from, and where its lines make it no pass their errors stand in place of its
# class's. `cut_off` is why a selected or requested job that did not succeed failed: the
# causes those results carry are not one fault, and only the skip is the filter's.
# $starts_nothing, over `changes`' result as `result` reads it, marks the dispatch whose `changes`
# did not succeed that the header judges apart: `rows` tests it after the `changes` row and ahead
# of the request's judgement and the classes', which there judge only a job whose result is
# `absent`.
read -r -d '' program <<'JQ' || true
include "ci-ok";
(.changes.outputs // {}) as $out
| ($out.requested_jobs // "") as $requested_text
| ($out.refusal // "") as $refusal
| ($requested_text != "") as $request
| ($requested_text | try fromjson catch null) as $parsed
| ($parsed | type == "array" and all(.[]; type == "string") and (length > 0 or $refusal != "")) as $requested_valid
| (if $requested_valid then $parsed else [] end) as $requested
| def selection($job): selection($job; $map; $out; $pr; $mg; $event);
  def request_only($job): request_only($job; $ro; $out; $event);
  def killed($job): $shutdown | any(. == $job);
  def result($job; $result):
    if $result == "failure" and killed($job) then "cancelled" else $result end;
  def cut_off($job; $result):
    if $result == "skipped" then
      "a skip here means the job's if: did not admit the run although changes chose it, a disagreement between the two the author must fix"
    elif $result == "cancelled" then
      if killed($job) then
        "a runner shutdown cut this one off: GitHub recorded a lost runner rather than this change breaking anything, and \(if $event == "merge_group" then "adding the pull request to the merge queue again is the whole of the remedy: ci.yaml's \"Refuse a re-run attempt of a merge-group run\" step fails ci-ok on every attempt above the first, so re-running this run cannot pass" else "re-running the job is the whole of the remedy" end)"
      else
        "a cancellation here is the job cut off rather than filtered out — its own timeout-minutes, a cancelled run or a force-cancel — so the job's log and its timeout-minutes say which, not its filter"
      end
    elif $result == "failure" then
      "this one failed: its log says what broke"
    else
      "a \($result) is no conclusion at all, so this verdict was reached before the job ended"
    end;
  result("changes"; .changes.result // "absent") as $changes
  | ($event == "workflow_dispatch" and $changes != "success") as $starts_nothing
  | def rows($job; $raw; $r):
    (if $r == null then result($job; $raw) else $r.result end) as $result
    | ($r != null and $r.errors != []) as $blocked
    | (if $r == null then ""
       elif $blocked then "no replacement run gave it a result"
       else "the result of replacement run \($r.runs | join(" and "))" end) as $via
    | (if $via == "" then "" else " (\($via))" end) as $in_parens
    | (if $via == "" then "" else "; \($via)" end) as $after
    | (select($result == "success") | ["passed", $job]),
    if $job == "changes" then
      ["info", "changes: \($result)\($in_parens)"],
      (select($starts_nothing)
       | ["info", "changes ended \($changes): a dispatch whose changes did not succeed starts no work job, so ci-ok names no job that was skipped for it"]),
      (select($result != "success" and ($blocked | not))
       | ["error", "changes ended \($result); it selects the jobs from this head's diff, so ci-ok passes only when it succeeded"])
    elif $starts_nothing and $result != "absent" then
      select($result != "skipped")
      | ["info", "\($job): \($result) (changes ended \($changes), so this dispatch starts no work job)"],
        ["error", "\($job) ended \($result) although changes ended \($changes): a dispatch whose changes did not succeed starts no work job (the dispatch term of each job's if: in ci.yaml), so this job started where it must not"]
    elif $request then
      if $requested | any(. == $job) then
        ["info", "\($job): \($result) (requested)"],
        (select($result != "success")
         | ["error", "\($job) ended \($result), but the request named it (needs.changes.outputs.requested_jobs holds it); a requested job must succeed, and \(cut_off($job; $result))"])
      else
        ["info", "\($job): \($result) (not requested)"],
        (select($result != "skipped")
         | ["error", "\($job) started on a request that does not name it: it ended \($result), and a request starts only the jobs needs.changes.outputs.requested_jobs names"])
      end
    elif ($ro | has($job)) then
      request_only($job) as $s
      | ["info", "\($job): \($result) (not selected: \($s.why))"],
        (select($s.gated and $result == "skipped")
         | ["not_run", "not run at this head: \($job) (selected by paths, held back on a pull request; only a request naming it starts it, never the merge queue, and `gh workflow run ci.yaml --ref <branch> -f job=\($job) -f pull-request=<n> -f head-sha=<sha> -f issue=<key> -f check=<id>` runs it here only for a check that names it)"]),
        (select($result != "skipped")
         | ["error", "\($job) ended \($result), but it starts only on a request naming it (its if: holds the request term with its own id) and this \($event) run is no request, so it started where its if: must not admit it"])
    elif ($always | any(. == $job)) then
      ["info", "\($job): \($result)\($in_parens)"],
      (select($result != "success" and ($blocked | not))
       | ["error", "\($job) ended \($result); \($job) runs on every change, so ci-ok passes only when it succeeded"])
    elif ($map | has($job)) then
      selection($job) as $s
      | ["info", "\($job): \($result) (\(if $s.selected then "selected" else "not selected" end): \($s.why)\($after))"],
        (select($s.gated and $result == "skipped")
         | ["not_run", "not run at this head: \($job) (selected by paths, held back on a pull request; \(queue_runs), and `gh workflow run ci.yaml --ref <branch> -f job=\($job) -f pull-request=<n> -f head-sha=<sha> -f issue=<key> -f check=<id>` runs it here only for a check that names it)"]),
        if $blocked then empty
        elif $result == "absent" then
          ["error", "\($job) is absent from NEEDS, but SELECTED_BY maps it to needs.changes.outputs.\($map[$job]); the ci-ok job's toJSON(needs) and ci-ok-report.sh both give every SELECTED_BY job a result, so this is a defect of whichever of them built NEEDS"]
        elif $s.selected and $result != "success" then
          ["error", "\($job) ended \($result), but changes selected it (\($s.why)); a selected job must succeed, and \(cut_off($job; $result))"]
        elif ($s.selected | not) and $result != "success" and $result != "skipped" then
          ["error", "\($job) ended \($result); a job changes did not select must succeed or be skipped"]
        else empty end
    else
      ["info", "\($job): \($result) (in none of ci-ok's classes\($after))"],
      ["error", "\($job) ended \($result), and ci-ok does not know what selects it; gate its if: on exactly one output of changes, leave every output of changes out of its if: when it runs on every change, or name it in CI_OK_EXEMPT when it is outside ci-ok's accounting"]
    end,
    (select($blocked) | $r.errors[] | ["error", .]);
  . as $needs
  | if $request then
      (select($refusal != "") | ["error", "the request was refused: \($refusal)"]),
      (select($requested_valid | not)
       | ["error", "needs.changes.outputs.requested_jobs is \($requested_text), which is no JSON list of the jobs a request starts; changes writes one on every request it accepts, and [] beside its refusal"]),
      ($needs | to_entries[] | rows(.key; .value.result // "absent"; .value.replacement)),
      (select($requested != [])
       | [$requested[] | select(. as $job | $needs | has($job))] as $counted
       | [$requested[] | select(. as $job | $needs | has($job) | not)] as $outside
       | ["pass", "the request of \($requested[0]) ran \(if $counted == [] then "no job ci-ok needs" else $counted | and_list end), and no other job started\(
           if $outside == [] then ""
           else "; ci-ok does not need \($outside | and_list), so \($outside | map("\(.)'s own check run") | and_list) \(if ($outside | length) == 1 then "carries its result" else "carry their results" end)" end)"])
    else
      ($always[] | select(. as $job | $needs | has($job) | not) | rows(.; "absent"; null)),
      ($needs | to_entries[] | rows(.key; .value.result // "absent"; .value.replacement)),
      ($map | keys_unsorted[] | select(. as $job | $needs | has($job) | not) | rows(.; "absent"; null))
    end
| @tsv
JQ
rows=$(jq -L "$script_dir" -r --arg event "$EVENT" --argjson map "$SELECTED_BY" --argjson pr "$PULL_REQUEST_ONLY" \
  --argjson mg "$MERGE_GROUP_ONLY" --argjson ro "$REQUEST_ONLY" --argjson always "$ALWAYS_RUN" --argjson shutdown "$shutdown" \
  "$program" <<<"$NEEDS")

errors=()
passed=()
not_run=()
pass_line=
while IFS=$'\t' read -r level text; do
  case $level in
    info) echo "$text" ;;
    error) errors+=("$text") ;;
    passed) passed+=("$text") ;;
    not_run) not_run+=("$text") ;;
    pass) pass_line=$text ;;
  esac
done <<<"$rows"

# The job summary, written only when a pull request held a job back (the header says why): the
# jobs that ran and passed, and apart from them each job its paths selected that did not run at
# this head.
if [ "${#not_run[@]}" -gt 0 ] && [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  verdict=success
  [ "${#errors[@]}" -eq 0 ] || verdict=failure
  passed_text=none
  [ "${#passed[@]}" -eq 0 ] || passed_text=$(jq -rn '$ARGS.positional | join(", ")' --args "${passed[@]}")
  {
    echo "### ci-ok: $verdict, and not every job its paths selected ran at this head"
    echo
    echo "**Not run at this head**, so this verdict says nothing of them:"
    echo
    printf -- '- %s\n' "${not_run[@]}"
    echo
    echo "**Ran and passed at this head:** $passed_text"
  } >>"$GITHUB_STEP_SUMMARY"
fi
# The same jobs as one notice annotation (the header says why). One annotation for all of them:
# Actions keeps at most ten notices a step. %0A is a workflow command's newline.
if [ "${#not_run[@]}" -gt 0 ]; then
  notice=$(printf '%s%%0A' "${not_run[@]}")
  echo "::notice title=ci-ok did not run every job this head's paths selected::${notice%\%0A}"
fi

if [ "${#errors[@]}" -gt 0 ]; then
  for error in "${errors[@]}"; do
    echo "::error::$error"
  done
  [ "${#not_run[@]}" -eq 0 ] || printf '%s\n' "${not_run[@]}"
  exit 1
fi
# A request's pass line names the requested job and the jobs of its list that ci-ok held to
# success. Every other pass line names the jobs it held to success, as the errors above name
# theirs: ALWAYS_RUN in the file's order, "a, b and c".
if [ -n "$pass_line" ]; then
  echo "$pass_line"
  exit 0
fi
always_run_text=$(jq -L "$script_dir" -r 'include "ci-ok"; and_list' <<<"$ALWAYS_RUN")
echo "$always_run_text succeeded, every job changes selected succeeded, and every other job succeeded or was skipped"
[ "${#not_run[@]}" -eq 0 ] || printf '%s\n' "${not_run[@]}"
