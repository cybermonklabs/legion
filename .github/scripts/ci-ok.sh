#!/usr/bin/env bash
# ci-ok is one of the checks main's ruleset requires of ci.yaml's router, and this script is
# its verdict. `.github/workflows/ci.yaml#ci-ok` job runs it over `toJSON(needs)`, needing every job of the file
# but itself and those CI_OK_EXEMPT names, and fails when this script does, so the job's own
# check run carries the verdict — and a job's check run is in its run's own check suite, where a
# check run POSTed with POST /repos/.../check-runs joins the first suite at that commit, which is
# another workflow's as often as not (post-check-run.sh's header holds the measurement). It
# passes only when `changes` succeeded, `planner_failed` is false, the held-work projection is
# valid, every job ALWAYS_RUN names succeeded, every job `changes` selected succeeded, and
# every job it did not select succeeded or was skipped. A continued planning failure is no pass.
#
# A selected job must succeed: skipped, cancelled or absent fails, and the error says which of
# the three it was, because they are not one fault. A skip means the job's `if:` did not admit
# the run although `changes` chose it — the two disagree, and whoever meets the failure has one
# of them to fix — and a verdict that accepted it would pass with nothing tested. A cancellation
# is the job cut off instead: its own `timeout-minutes` (a job its limit cut off reports
# `cancelled`, measured on probe run 41869007039), a cancelled run, a force-cancel, or a runner
# shutdown, none of them the filter's doing, so that error sends the author to the job's log and
# its limit rather than to its `if:`.
#
# A runner shutdown is the one of those that GitHub reports as a `failure`: the platform takes
# the machine away under a running job and the job's check run carries the runner's "has
# received a shutdown signal" annotation beside exit code 143 (runner-shutdown.sh holds the
# reading, and which fields of which endpoint it is). Such a job is read here as cancelled
# unless a failure annotation of it names another exit code: that is usually a step that broke
# the job, but a step allowed to fail leaves the same annotation on a job that succeeds, so a
# job whose `continue-on-error` steps fail on purpose — the `tool-fallback` job, whose steps are
# in .github/workflows/ci-job-tool-fallback.yaml — is not read as killed once one of those steps
# has failed, and a runner shutdown then stays a failure with the job's own log for a remedy.
# Where a job is read as cancelled
# and `changes` selected it, its error names the shutdown and its remedy rather than the job's
# own log or its `timeout-minutes`: nothing the change did failed, and nothing in the job's own
# limits would have saved it. The verdict's other branches
# print the sentence each of them always prints, naming the result — now `cancelled` — and no
# shutdown: `changes`, which selects the jobs from this head's diff; a job ALWAYS_RUN names,
# which runs on every change; a job `changes` did not select, which must succeed or be skipped;
# and a job in none of ci-ok's four classes, which it does not know what selects. The verdict
# does not move — a selected job that did not succeed fails ci-ok whichever of the two it is —
# so the pull request still goes red, and what changes is who it sends the author to.
# A failure runner-shutdown.sh cannot read that way stays a failure.
# A report's child may receive _RUNNER_SHUTDOWN_REFUSED_ROUTE, the exact resource that report
# already read as permanently refused. The shutdown reader suppresses only that request.
# Its nonzero payload is never interpreted as killed-job names. Ordinary failures retain a
# fresh observation, and standalone verdicts receive no report-scoped value.
#
# A re-run of only the failed jobs leaves no such skip: `gh run rerun <id> --failed` was
# measured twice on pull request #2734, and each re-run kept 30 of the run's 31 jobs, ran only
# the failed job again, and ci-ok passed both times. A merge_group run of ci.yaml is never
# re-run at all: every job of a re-run attempt of a merge-group run but the `ci-ok` and `pr-title`
# jobs skips, each held back by a term of its own `if:`, deliberately, because a group is tested
# once, and a pull request the queue removed is tested again when it is added again. Those two
# jobs run on such an attempt, because each is named for a required check and
# a skipped job's check run is a passing required check; a step of each fails the attempt before
# this script judges anything, so the run of skips it leaves never reaches this verdict.
#
# Its inputs, from the ci-ok job's step and from ci-ok-report.sh:
#   NEEDS              `changes`' result and outputs, as `toJSON(needs.changes)` gives them, and
#                      every other job's result, in the shape `toJSON(needs)` would give it.
#                      The planner's `bazel_units` lists admitted units and legs, not held work.
#                      Its validated `held_back` projection distinguishes measured holds from
#                      work the tool never reached; `pull_request_legs` records partial matrices.
#                      `planner_failed` is true when configured planning or placement failed:
#                      even when a valid full manifest runs its work, this verdict fails on that
#                      output alone. A successful `changes` conclusion cannot override it.
#   EVENT              the actual event this run is judged as (`github.event_name`).
#   SELECTED_BY        a JSON object mapping every job but those ALWAYS_RUN names to the
#                      `changes` output its `if:` tests; the job is selected when that output is
#                      'true' (ci-ok.jq). ci-ok-classes.sh reads it off ci.yaml's jobs.
#   PULL_REQUEST_ONLY  a JSON array of the SELECTED_BY jobs whose `if:` also holds
#                      `needs.changes.outputs.pull_request == 'true'`: one is selected only when
#                      EVENT is pull_request, except for PULL_REQUEST_ON_SCHEDULE below.
#                      ci-ok-classes.sh reads it off ci.yaml's jobs.
#   PULL_REQUEST_ON_SCHEDULE
#                      a JSON array of the PULL_REQUEST_ONLY jobs whose grouped pull-request
#                      gate also admits `github.event_name == 'schedule'`: EVENT=schedule selects
#                      them too. ci-ok-classes.sh reads the alternative off ci.yaml's jobs.
#   MERGE_GROUP_ONLY   a JSON array of the SELECTED_BY jobs whose `if:` also holds
#                      `github.event_name == 'merge_group'`: this verdict selects them on
#                      merge_group, schedule, or a dispatch whose changes.outputs.train is true.
#                      ci-ok-classes.sh reads the class off ci.yaml's jobs.
#                      Other measured pull-request holds use `changes.outputs.held_back`,
#                      including held producers and legs inside a successful mixed caller.
#                      No label overrides that placement, and full-lane fast jobs do not
#                      replace the browser pull-request lane's shard coverage.
#   ALWAYS_RUN         a JSON array of the jobs no `changes` output gates, `changes` among them:
#                      each runs on every change, so ci-ok passes only when it succeeded, and a
#                      skip, a cancellation or an absence fails. ci-ok-classes.sh reads it off
#                      ci.yaml's jobs too, and check-workflow-files.sh (rule 16) refuses a job of that
#                      file, but those CI_OK_EXEMPT names, that falls in none of the four classes.
#   EXEMPT             optional JSON array from CI_OK_EXEMPT, default []: these dependencies make
#                      one-job re-runs reach ci-ok, but their own checks decide their results.
#   GH_TOKEN           the job's github.token, with `checks: write` (or `checks: read`): a job
#                      that ends `failure` is asked about on the commit's check runs, where the
#                      runner's shutdown annotation tells a platform kill from a fault of the
#                      change (runner-shutdown.sh).
#   HEAD_SHA           the commit this run's check runs are on: a pull request's head or
#                      github.sha, which is the expression ci.yaml's ci-ok job and the
#                      ci-ok-report action both already pass.
#   GITHUB_REPOSITORY, GITHUB_RUN_ID, as Actions sets them: the run those check runs are of.
#   GITHUB_STEP_SUMMARY, optional, as Actions sets it: the job summary the not-run list goes to.
#   GITHUB_RUN_ATTEMPT, as Actions sets it: distinguish an earlier attempt's recorded train
#                      refusal from one computed by this attempt.
# A job of NEEDS that neither ALWAYS_RUN, SELECTED_BY nor EXEMPT names fails (ci-ok does not know
# what to make of its result), as does a job either of the first two names that is absent from NEEDS. It
# prints every job's result and whether it was selected, and an `::error::` for each failure
# naming the job, its result and why.
#
# The validated `held_back` projection names work the tool reached but a pull request did not
# run, including producers and legs inside a successful mixed caller. Whole-caller skips are
# accepted like other unselected skips, but are not passes. After either verdict each held
# producer gets its own `not run at this head` line, apart from the jobs that ran and passed.
# The job summary and one notice annotation repeat those lines so the pull request's checks
# show what a green ci-ok did not run. The explanation states that the merge group requests
# every required eligible target and native Bazel caches decide reuse. A run that held
# nothing back writes no summary or notice; merge-group reports therefore write neither.
#
# Run from anywhere:
#   NEEDS=... EVENT=... SELECTED_BY=... PULL_REQUEST_ONLY=... PULL_REQUEST_ON_SCHEDULE=... \
#     MERGE_GROUP_ONLY=... ALWAYS_RUN=... GH_TOKEN=... HEAD_SHA=... .github/scripts/ci-ok.sh
# ci.yaml's ci-ok job runs it over every job's result, and ci-ok-report.sh over the results it
# reads for the failing ci-ok it posts at once on a decided merge-group run; its tests are in
# ci-ok.test.sh, which ci.yaml's test job runs.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/runner-shutdown.sh
source "$script_dir/runner-shutdown.sh"
for input in NEEDS EVENT SELECTED_BY PULL_REQUEST_ONLY PULL_REQUEST_ON_SCHEDULE MERGE_GROUP_ONLY \
  ALWAYS_RUN GH_TOKEN HEAD_SHA GITHUB_REPOSITORY GITHUB_RUN_ID; do
  if [ -z "${!input:-}" ]; then
    echo "::error::ci-ok.sh needs $input in its environment"
    exit 1
  fi
done
EXEMPT=${EXEMPT:-[]}
if ! jq -e 'type == "array" and all(.[]; type == "string")' <<<"$EXEMPT" >/dev/null 2>&1; then
  echo "::error::EXEMPT is not a JSON array of job names: $EXEMPT"
  exit 1
fi
if ! jq -e 'type == "object"' <<<"$NEEDS" >/dev/null 2>&1; then
  echo "::error::NEEDS is not a JSON object: $NEEDS"
  exit 1
fi
if ! jq -e 'type == "object" and all(.[]; type == "string")' <<<"$SELECTED_BY" >/dev/null 2>&1; then
  echo "::error::SELECTED_BY is not a JSON object of job to output name: $SELECTED_BY"
  exit 1
fi
for list in PULL_REQUEST_ONLY PULL_REQUEST_ON_SCHEDULE MERGE_GROUP_ONLY; do
  if ! jq -e --argjson map "$SELECTED_BY" 'type == "array" and all(.[]; type == "string" and (. as $job | $map | has($job)))' \
    <<<"${!list}" >/dev/null 2>&1; then
    echo "::error::$list is not a JSON array of jobs SELECTED_BY names: ${!list}"
    exit 1
  fi
done
if ! jq -e 'type == "array" and all(.[]; type == "string") and any(. == "changes")' \
  <<<"$ALWAYS_RUN" >/dev/null 2>&1; then
  echo "::error::ALWAYS_RUN is not a JSON array of job names naming changes, whose outputs every other job is judged by: $ALWAYS_RUN"
  exit 1
fi

# Refusals and serialized same-head runs test nothing here. They must leave every work
# job skipped, not merely unselected. The latter also requires the source's final live verdict.
refusal=$(jq -r '.changes.outputs.refusal // ""' <<<"$NEEDS")
same_head_run=$(jq -r '.changes.outputs.same_head_run // ""' <<<"$NEEDS")
if [ -n "$refusal" ] || [ -n "$same_head_run" ]; then
  special_status=0
  if ! jq -e --argjson selected "$SELECTED_BY" --argjson always "$ALWAYS_RUN" --argjson exempt "$EXEMPT" '
    . as $needs | .changes.result == "success"
    and .changes.outputs.planner_failed != "true"
    and all((($selected | keys_unsorted) + $always | unique | .[] | select(. != "changes"));
      $needs[.].result == "skipped")
    and all(to_entries[] | select(.key != "changes" and (.key as $job | $exempt | index($job) | not)); .value.result == "skipped")
    ' <<<"$NEEDS" >/dev/null; then
    echo "::error::refusal/same_head_run requires successful changes and every work job skipped"
    special_status=1
  fi
  if [ -n "$refusal" ]; then
    changes_result=$(jq -r '.changes.result' <<<"$NEEDS")
    train_refusal="^attempt ([0-9]+) of the owner's merge train, started by ([^,]+), is refused$"
    if [ "$changes_result" != success ]; then
      # A step that fails while it writes GITHUB_OUTPUT can leave part of the refusal line.
      echo "::error::changes ended $changes_result, so its refusal output is no recorded refusal; a re-run of all jobs runs changes again"
    elif [[ $refusal =~ $train_refusal ]] && [ "${BASH_REMATCH[1]}" -lt "${GITHUB_RUN_ATTEMPT:-0}" ]; then
      echo "::error::recorded dispatch refusal: $refusal; that attempt selected no train work. This attempt re-ran only part of the run; an owner's re-run of all jobs plans the train again."
    else
      echo "::error::dispatch refusal: $refusal"
    fi
    exit 1
  fi
  if [ "$EVENT" != pull_request ] || ! [[ $same_head_run =~ ^[0-9]+$ ]] || [ "$same_head_run" = "$GITHUB_RUN_ID" ]; then
    echo "::error::same_head_run=$same_head_run is not another pull-request work run"
    exit 1
  fi
  if ! source_jobs=$(gh_read gh api --paginate \
    "repos/$GITHUB_REPOSITORY/actions/runs/$same_head_run/jobs?filter=latest&per_page=100"); then
    echo "::error::same_head_run=$same_head_run latest-attempt jobs could not be read"
    exit 1
  fi
  if ! jq -e -s '
    length > 0 and all(.[]; type == "object" and (.jobs | type) == "array"
      and (.total_count | type) == "number")
    and (map(.total_count) | unique | length) == 1
    and ([.[].jobs[].id] | unique | length) == .[0].total_count
    and ([.[].jobs[] | select(.name == "ci-ok")] | length) == 1
    and all(.[].jobs[] | select(.name == "ci-ok"); .status == "completed" and .conclusion == "success")
    ' <<<"$source_jobs" >/dev/null; then
    echo "::error::same_head_run=$same_head_run has no completed successful latest-attempt ci-ok (or its jobs read is unusable)"
    exit 1
  fi
  echo "same_head_run=$same_head_run: its latest-attempt ci-ok completed success; every work job here skipped"
  exit "$special_status"
fi

# Which of this run's failures were a runner shutdown rather than a fault of the change: the
# platform takes the machine away under a running job, GitHub reports that job `failure`, and
# its check run carries the runner's shutdown annotation beside exit code 143.
# runner_shutdown_kills reads the pair off this run's check runs (runner-shutdown.sh says which
# fields of which endpoint, and why a job it cannot read that way is no kill), and the program
# below reads each job it names as cancelled. A read GitHub refused leaves the list empty, with
# that script's warning in the log, so every failure stands as a failure.
mapfile -t failed < <(jq -r --argjson exempt "$EXEMPT" 'to_entries[] | select(.value.result == "failure" and (.key as $job | $exempt | index($job) | not)) | .key' <<<"$NEEDS")
shutdown='[]'
if [ "${#failed[@]}" -gt 0 ] && killed_jobs=$(runner_shutdown_kills "${failed[@]}"); then
  shutdown=$(jq -R -s 'split("\n") | map(select(. != ""))' <<<"$killed_jobs")
fi

# Render the actual placement reader's validated held projection, including jobs inside a
# successful mixed caller. This reports placement; it does not classify or select work again.
held_names='{}'
if [ "$EVENT" = pull_request ] && jq -e '(.changes.outputs.held_back // "") | try (fromjson | type == "object" and length > 0) catch false' \
  <<<"$NEEDS" >/dev/null; then
  held_names=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import json, os, sys
from pathlib import Path
import yaml

scripts = Path(sys.argv[1])
sys.path.insert(0, str(scripts))
from workflow_expressions import Evaluator, Refused, interpolate, known, resolved_matrix, workflow_inputs

needs = json.loads(os.environ["NEEDS"])
held = json.loads(needs["changes"]["outputs"]["held_back"])
names = {}
root = scripts.parent.parent
ci = yaml.safe_load((root / ".github/workflows/ci.yaml").read_text())
context = {"github": {"event_name": os.environ["EVENT"]}, "needs": needs, "inputs": {}}
for caller, jobs in held.items():
    if jobs is None:
        names[caller] = [caller]
        continue
    call = ci["jobs"][caller]
    workflow = yaml.safe_load((root / call["uses"].removeprefix("./")).read_text())
    inputs = workflow_inputs(workflow, call.get("with") or {}, context)
    matrix_context = dict(context, github={"event_name": "merge_group"}, inputs=inputs)
    full_matrix_inputs = dict(inputs, **{"ci-ok-changes": "{}"}) if "ci-ok-changes" in inputs else inputs
    full_matrix_context = dict(context, github={"event_name": "merge_group"}, inputs=full_matrix_inputs)
    rendered = []
    for job_id, legs in jobs.items():
        job = workflow["jobs"][job_id]
        matrix = (job.get("strategy") or {}).get("matrix")
        if matrix is None:
            rows = [{}]
        else:
            if legs is not None:
                axes = [key for key in matrix if key not in ("include", "exclude")]
                if len(axes) != 1:
                    raise Refused(f"{caller}/{job_id}: held legs need one matrix axis")
                matrix = dict(matrix, **{axes[0]: legs})
                rows, unresolved = resolved_matrix(matrix, Evaluator(matrix_context))
            else:
                rows, unresolved = resolved_matrix(matrix, Evaluator(full_matrix_context))
            if unresolved:
                raise Refused(f"{caller}/{job_id}: cannot resolve held matrix: {unresolved}")
        for row in rows:
            name = known(interpolate(job.get("name", job_id), Evaluator(dict(context, inputs=inputs, matrix=row))))
            rendered.append(f"{caller} / {name}")
    names[caller] = rendered
print(json.dumps(names))
PY
  )
fi

# One row per line, tab-separated: `info` and the line to print, `error` and the ::error:: text,
# `passed` and a job that ended `success`, or `not_run` and the line naming a job a pull request
# held back. Every job is printed in NEEDS order, after each ALWAYS_RUN job NEEDS lacks and before
# each SELECTED_BY job it lacks. A job $shutdown names ended `failure` only because its runner was
# shut down, so `result` reads it as cancelled. `cut_off` is why a selected job that did not
# succeed failed: the causes those results carry are not one fault, and only the skip is the
# filter's.
read -r -d '' program <<'JQ' || true
include "ci-ok";
(.changes.outputs // {}) as $out
| def selection($job): selection($job; $map; $out; $pr; $pr_schedule; $mg; $event);
  def killed($job): $shutdown | any(. == $job);
  def result($job; $result):
    if $result == "failure" and killed($job) then "cancelled" else $result end;
  def cut_off($job; $result):
    if $result == "skipped" then
      if $event == "workflow_dispatch" and $out.train == "true" then
        "on the owner's merge train a skip can come from another account's attempt or from a job it needs that did not succeed: an owner's re-run of all jobs, or of this job once its needs succeed, runs it"
      else "a skip here means the job's if: did not admit the run although changes chose it, a disagreement between the two the author must fix"
      end
    elif $result == "cancelled" then
      if killed($job) then
        "a runner shutdown cut this one off: its check run carries the runner's \"has received a shutdown signal\" annotation and exit code 143, so GitHub took the machine away under the job rather than this change breaking anything, and \(if $event == "merge_group" then "adding the pull request to the merge queue again is the whole of the remedy: ci.yaml's \"Refuse a re-run attempt of a merge-group run\" step fails ci-ok on every attempt above the first, so re-running this run cannot pass" else "re-running the job is the whole of the remedy" end)"
      else
        "a cancellation here is the job cut off rather than filtered out — its own timeout-minutes, a cancelled run or a force-cancel — so the job's log and its timeout-minutes say which, not its filter"
      end
    elif $result == "failure" then
      "this one failed: its log says what broke"
    else
      "a \($result) is no conclusion at all, so this verdict was reached before the job ended"
    end;
  def rows($job; $raw):
    result($job; $raw) as $result |
    (select($result == "success") | ["passed", $job]),
    if $job == "changes" then
      ["info", "changes: \($result)"],
      (select($result != "success")
       | ["error", "changes ended \($result); it selects the jobs from this head's diff, so ci-ok passes only when it succeeded"]),
      (select($out.planner_failed != "false")
       | ["error", "changes did not produce a complete configured plan (needs.changes.outputs.planner_failed is not false), so this run cannot pass"]),
      (select(($out.held_back | try (fromjson | type == "object") catch false) != true)
       | ["error", "changes has no valid held-work projection, so this run cannot pass"])
    elif ($always | any(. == $job)) then
      ["info", "\($job): \($result)"],
      (select($result != "success")
       | ["error", "\($job) ended \($result); \($job) runs on every change, so ci-ok passes only when it succeeded"])
    elif ($map | has($job)) then
      selection($job) as $s
      | ["info", "\($job): \($result) (\(if $s.selected then "selected" else "not selected" end): \($s.why))"],
        if $result == "absent" then
          ["error", "\($job) is absent from NEEDS, but SELECTED_BY maps it to needs.changes.outputs.\($map[$job]); the ci-ok job's toJSON(needs) and ci-ok-report.sh both give every SELECTED_BY job a result, so this is a defect of whichever of them built NEEDS"]
        elif $s.selected and $result != "success" then
          ["error", "\($job) ended \($result), but changes selected it (\($s.why)); a selected job must succeed, and \(cut_off($job; $result))"]
        elif ($s.selected | not) and $result != "success" and $result != "skipped" then
          ["error", "\($job) ended \($result); a job changes did not select must succeed or be skipped"]
        else empty end
    else
      ["info", "\($job): \($result) (in none of ci-ok's four classes)"],
      ["error", "\($job) ended \($result), and ci-ok does not know what selects it; gate its if: on exactly one output of changes, leave every output of changes out of its if: when it runs on every change, or name it in CI_OK_EXEMPT when it is outside ci-ok's accounting"]
    end;
  . as $needs
  | ($always[] | select(. as $job | $needs | has($job) | not) | rows(.; "absent")),
    ($needs | to_entries[] | select(.key as $job | $exempt | index($job) | not) | rows(.key; .value.result // "absent")),
    ($map | keys_unsorted[] | select(. as $job | $needs | has($job) | not) | rows(.; "absent")),
    (($needs | keys_unsorted[]) as $job | $held_names[$job][]?
     | ["not_run", "not run at this head: \(.) (reached by the tool, held back on a pull request; \(queue_runs))"])
| @tsv
JQ
rows=$(jq -L "$script_dir" -r --arg event "$EVENT" --argjson map "$SELECTED_BY" --argjson pr "$PULL_REQUEST_ONLY" \
  --argjson pr_schedule "$PULL_REQUEST_ON_SCHEDULE" --argjson mg "$MERGE_GROUP_ONLY" \
  --argjson always "$ALWAYS_RUN" --argjson exempt "$EXEMPT" --argjson shutdown "$shutdown" \
  --argjson held_names "$held_names" "$program" <<<"$NEEDS")

errors=()
passed=()
not_run=()
while IFS=$'\t' read -r level text; do
  case $level in
    info) echo "$text" ;;
    error) errors+=("$text") ;;
    passed) passed+=("$text") ;;
    not_run) not_run+=("$text") ;;
  esac
done <<<"$rows"

# The job summary, written only when a pull request held a job back (the header says why): the
# jobs that ran and passed, and apart from them each job the tool reached that did not run at
# this head.
if [ "${#not_run[@]}" -gt 0 ] && [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  verdict=success
  [ "${#errors[@]}" -eq 0 ] || verdict=failure
  passed_text=none
  [ "${#passed[@]}" -eq 0 ] || passed_text=$(jq -rn '$ARGS.positional | join(", ")' --args "${passed[@]}")
  {
    echo "### ci-ok: $verdict, and not every job the tool reached ran at this head"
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
  echo "::notice title=ci-ok did not run every job the tool reached at this head::${notice%\%0A}"
fi

if [ "${#errors[@]}" -gt 0 ]; then
  for error in "${errors[@]}"; do
    echo "::error::$error"
  done
  [ "${#not_run[@]}" -eq 0 ] || printf '%s\n' "${not_run[@]}"
  exit 1
fi
# The pass line names the jobs it held to success, as the errors above name theirs: ALWAYS_RUN in
# the file's order, "a, b and c".
always_run_text=$(jq -r 'if length > 1 then (.[:-1] | join(", ")) + " and " + .[-1] else .[0] end' <<<"$ALWAYS_RUN")
echo "$always_run_text succeeded, every job changes selected succeeded, and every other job succeeded or was skipped"
[ "${#not_run[@]}" -eq 0 ] || printf '%s\n' "${not_run[@]}"
