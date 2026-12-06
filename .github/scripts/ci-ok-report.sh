#!/usr/bin/env bash
# Posts the failing ci-ok of a merge-group run from the job whose own result decides the group, in
# that job's last step, the moment it ends. Every other verdict is `.github/workflows/ci.yaml#ci-ok` job's: that
# job needs every job of the run, fails when ci-ok.sh's verdict over their results is failure, and
# its own check run is the ci-ok main's ruleset reads.
#
# Why the verdict is a job and this post is not. A check run POSTed with
# POST /repos/.../check-runs joins the Actions App's first check suite at that commit rather than
# the posting run's, which is another workflow's as often as not and a suite the merge queue then
# does not read: post-check-run.sh's header holds the measurement. A job's own check run is in
# its run's own suite by construction, so the verdict is a job. What that shape costs is the
# verdict job's wait for a runner of its own, which it begins only once the last of its needs has
# ended; docs/solutions/github/join-a-job-to-the-ci-router.md holds every reading of that wait.
# The verdict is a job all the same, because one that lands late is right while one filed in
# another workflow's suite blocks the head until a person re-runs it.
#
# What this early post buys is the one thing that job cannot: the ci-ok job waits for every job of
# the run, so on a merge-group run a failure has already lost it would post the failing verdict
# only once every other job had ended. Posted from here, the queue reads the verdict at the first
# failure, takes the pull request out and rebuilds the groups above it without waiting for the
# rest of the run.
#
# The queue takes a failed entry out only once every group in front of it has ended (measured on
# 2026-11-22: #4812 left the queue at 07:17:29Z, one second after #4878 in front of it merged,
# though its early post went up at about 06:39Z). So for a group behind the front, an early post
# buys one thing: the entry leaves the moment the groups in front of it end, where without it the
# entry leaves once its own run has ended as well, or when a later job of that run fails once the
# group is the front, whichever comes first. That wait is the cost of posting nothing here.
# Measured over the 8 groups that failed from #4983 to 2026-11-23T02:23Z, it was nothing for the
# 6 whose runs ended before they became the front, and 1.9 and 5.6 minutes for #4999 and #4900,
# which became the front before their runs ended; this job holding its runner until the group is
# the front would have cost 17 to 41 minutes of that runner per failing job to buy those minutes.
# The early post costs the queue far more: the queue counts a group whose ci-ok failed as no
# longer building, so it builds the next entry at once, on top of the failed one. With one entry
# that broke every group built on it, that built 41 groups in 28 minutes (06:37Z to 07:05Z) under
# a limit of five building, every run kept its runners to its end, and the installation's API
# budget for the hour ran out at 07:21Z. So a group whose base, the merge group's parent commit,
# is not the tip of the queue's branch posts nothing here: its run's ci-ok job reaches the verdict
# at the end of the run and holds a failing one until the group is the front (ci-ok-hold.sh, whose
# header measures the groups a failing verdict concluded behind the front still built), so the
# group counts as building until the verdict can take it out. That tip is read once, and only on
# a run this job's result would decide; a read GitHub refuses three times leaves the group
# treated as the front and the post made, as every other refusal here prefers the failing
# verdict.
#
# The post carries the external_id ci-ok-post:<this run's id>, which is the marker
# ci-ok-reconcile.sh looks for: that step rewrites a ci-ok check run whose external_id carries
# that prefix or is empty, the post of the release before the marker, and leaves alone one that
# carries a UUID, a job's own check run. post-check-run.sh's header says what that field holds in
# each case.
#
# So it posts on a merge_group run of the queue's front group and nowhere else, and there only in
# one of four cases: this job's own result is a failure or a cancellation (`cancelled` is what a
# job its own `timeout-minutes` cut off carries, and it decides the group just as a failure does),
# or `changes` failed or was cancelled (its own time limit cuts it off as `cancelled`), which
# leaves the jobs it selects unrun and the group untested. On every other run, on a merge-group
# run nothing has decided yet, and on one whose group stands behind the front, this script prints
# what it saw and exits 0: the ci-ok job posts that run's verdict. A pull request needs no early
# post, since no queue holds it and its run is cancelled by the next push.
#
# A failure caused only by a lost runner decides nothing about the change (CL8), and
# ci-ok-replace.sh reads it off an ended job's steps, annotations and log through
# runner-shutdown.sh's shared three forms. So a lost `changes`, a lost producer and the merge
# job's lost legs post nothing (below). This job's own failure is never read so: while this step
# runs its annotations and log are not final, nothing here reads them, and a failure of this job
# posts whatever a job beside it shows. A refused read leaves a failure a failure and the post is
# made.
#
# Nor does a job cancelled from outside its run decide anything, nor one that ended only because
# of such a job, since the verdict runs its work again in a replacement run of ci.yaml.
# So four more cases post nothing, each printing why, and each leaves the group to the ci-ok job,
# whose verdict reads the replacement and fails the group on any failure:
#   - this job ended `cancelled` before its own limit, and no step of it concluded `failure`
#     before the cancel. The job's own log is not final while this step runs, so it is never read
#     here: the verdict reads it once the job has ended (CL6c, CL7). A cancel at or past the limit
#     is its own limit (CL6), and a job whose limit is unknown is no outside cancel (CL6b): both
#     post the failing ci-ok.
#   - `changes` ended `failure` or `cancelled`, and ci-ok-replace.sh classes it `outside` (CL7,
#     CL8). This is read only when this job's own result decided nothing, so a job that failed on
#     its own beside a lost `changes` posts at once.
#   - this job ended `failure`, or `cancelled` after that step failed, on its wait's marker: the
#     action's input `upstream` names the producer the wait ended on, ci-ok-replace.sh classes
#     that producer `outside`, and the one step of the job that failed is, by its definition in
#     the workflow files, a wait for that producer (CL9).
#   - this job is one that runs after a failed need (CL9b, dispatch-browser.yaml's merge), it
#     ended `failure`, its only failed steps are the three that a lost leg makes fail, its merged
#     report ($RUNNER_TEMP/report.json) holds no failed row or does not exist, and every job it
#     needs that ended neither `success` nor `skipped` is classed `outside`, one at least.
# ci-ok-replace.sh's helpers give this job's limit, its cancel moment, its run time and its
# definition, read from the same workflow files as its classes. Every read it cannot make, and
# every job it cannot class, leaves the failure standing and the post made, so this gives no job a
# pass.
#
# A decided run is read once before the post, so the check's summary names every job's result: the
# run's jobs route (the latest attempt's, as GitHub lists them), where a job GitHub shows
# completed stands at its conclusion, a called workflow's jobs (`<job> / <its job>`) together, one
# still queued or running at that status (`queued`, `in_progress`), and one the route does not
# list at all as `unlisted`. The reporting job is the one exception: the route shows it
# `in_progress`, because this step is still running, so its own JOB_STATUS stands for it. Nothing
# but a success is a success there, so ci-ok.sh's verdict is failure, which is right: a selected
# job that did not succeed fails ci-ok, and the group this run tests cannot merge.
#
# The read takes 30 jobs to a page and follows every page (`--paginate`). A run of ci.yaml can have
# more than 100 jobs: run 46179591750, a pull request labelled full-ci, had 122. Read on 2026-11-28,
# this route at 100 to a page answered HTTP 502 after 11 s on both tries, and at 30 to a page each
# of its five pages answered in 0.9 to 4.9 s (dispatch-browser-run-reads.sh's head gives the same
# run's attempt route at each size).
#
# A jobs read GitHub refuses at every attempt records every job as `unread`, which is no success
# either, and the verdict goes up all the same: it is failing whatever those jobs go on to do, and
# waiting for a read this job cannot make would leave the group with no ci-ok at all until
# GitHub's 180-minute check timeout took its pull request out of the queue. Every read here, and
# the post, is retried on gh-read.sh's one ladder, whose GH_RETRY_SECONDS is the tests' knob for
# the delay (that file says when it stops sooner); a post refused at every attempt fails the step
# with nothing posted, and the run's other jobs run on — the ci-ok job then posts the verdict at
# the end of the run, unless .github/workflows/merge-group-removed.yaml force-cancels the run first,
# when the queue deletes the group's branch, which leaves every `if: always()` step skipped.
#
# The verdict is ci-ok.sh's, over the NEEDS this script builds: `changes`' result and outputs as
# `toJSON(needs.changes)` gave them to the reporting job, and every other job's result as above.
#
# Its inputs, from the ci-ok-report action's env:
#   GH_TOKEN           the job's github.token, with `actions: read` (the run's jobs),
#                      `contents: read` (the tip of the queue's branch) and `checks: write` (the
#                      post, and the check-run annotations runner-shutdown.sh reads, which
#                      `checks: read` would carry too).
#   JOB                the reporting job's id in ci.yaml; a called workflow's job passes the id of
#                      the ci.yaml job that calls it.
#   JOB_STATUS         that job's `job.status`: success, failure or cancelled.
#   CHANGES            `toJSON(needs.changes)` of the reporting job.
#   EVENT              `github.event_name`.
#   HEAD_SHA           the commit ci-ok is for (post-check-run.sh).
#   BASE_SHA, BASE_REF the merge group's parent commit and the queue's branch
#                      (`github.event.merge_group.base_sha` and `.base_ref`); a merge_group run
#                      needs both, and every other run reads neither.
#   GITHUB_REPOSITORY, GITHUB_RUN_ID, GITHUB_SERVER_URL, as Actions sets them.
#   RUNNER_NAME        as Actions sets it: the runner this job runs on, by which the script finds
#                      this job among the run's jobs, the one job on that runner that has not
#                      completed. Read only on a merge-group run this job's result would decide.
#   RUNNER_TEMP        as Actions sets it: where dispatch-browser.yaml's merge job wrote its merged
#                      report.json. Read only for that job.
#   UPSTREAM           optional, the action's input `upstream`: the producer, as the run's jobs
#                      name it, whose outside cancel this job's wait step ended on. The wait gives
#                      it as a step output when it writes its marker, and it is empty otherwise.
#   CI_OK_WORKFLOW     optional: the router's file, .github/workflows/ci.yaml beside this script
#                      by default (the copy of the commit the run checked out). ci-ok-classes.sh
#                      reads each job's class off its `if:` there, and the classes are handed to
#                      ci-ok.sh, which judges a job by the class its name is in. ci-ok-replace.sh
#                      reads the limits and definitions of the jobs there and in the files it calls.
#
# Run from anywhere: JOB=... JOB_STATUS=... CHANGES=... EVENT=... HEAD_SHA=... \
#   BASE_SHA=... BASE_REF=... .github/scripts/ci-ok-report.sh
# Its tests are in ci-ok-report.test.sh, which ci.yaml's test job runs.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
workflow=${CI_OK_WORKFLOW:-$script_dir/../workflows/ci.yaml}
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"
# shellcheck source=.github/scripts/ci-ok-replace.sh
source "$script_dir/ci-ok-replace.sh"
for input in GH_TOKEN JOB JOB_STATUS CHANGES EVENT HEAD_SHA GITHUB_REPOSITORY GITHUB_RUN_ID GITHUB_SERVER_URL; do
  if [ -z "${!input:-}" ]; then
    echo "::error::ci-ok-report.sh needs $input in its environment"
    exit 1
  fi
done
if [ "$EVENT" = merge_group ]; then
  for input in BASE_SHA BASE_REF; do
    if [ -z "${!input:-}" ]; then
      echo "::error::ci-ok-report.sh needs $input in its environment on a merge_group run"
      exit 1
    fi
  done
fi
if ! jq -e 'type == "object" and (.result | type == "string")' <<<"$CHANGES" >/dev/null 2>&1; then
  echo "::error::CHANGES is not toJSON(needs.changes): $CHANGES"
  exit 1
fi
changes_result=$(jq -r .result <<<"$CHANGES")
# This run's own files: the jobs read, the check's summary, ci-ok-replace.sh's scratch
# (replace_scratch), where its helpers keep what they read of the workflow files, and
# runner-shutdown.sh's cache, which every classify below and the verdict share: a classify reads
# only jobs that have ended, whose annotations and logs do not change.
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
replace_scratch=$scratch
export RUNNER_SHUTDOWN_CACHE=$scratch/cache

# Whether this run's group is the front of the queue: true when the queue's branch is at the
# group's base, so no group stands in front of it, and when GitHub refuses that read three times,
# which leaves the post as it was before this read existed. It sets tip for the line that says why
# nothing went up.
tip=
front_of_queue() {
  if ! tip=$(gh_read gh api "repos/$GITHUB_REPOSITORY/git/ref/${BASE_REF#refs/}" --jq .object.sha); then
    echo "::warning::GitHub refused the tip of $BASE_REF three times, so this group may stand behind the front of the queue; the failing ci-ok goes up all the same, as every other refusal here prefers the failing verdict"
    return 0
  fi
  [ "$tip" = "$BASE_SHA" ]
}
if [ "$EVENT" = merge_group ]; then
  case "$JOB_STATUS/$changes_result" in
    failure/* | cancelled/* | */failure | */cancelled)
      if ! front_of_queue; then
        echo "$JOB ended $JOB_STATUS (changes ended $changes_result) on a merge-group run whose group stands behind the front of the queue: its base $BASE_SHA is not $tip, the tip of $BASE_REF. The queue takes its pull request out only once the groups in front of it have ended, and an early post would let the queue build another group on this one, so nothing is posted from here; the ci-ok job reaches this run's verdict at the end of the run and holds a failing one until the group is the front"
        exit 0
      fi
      ;;
  esac
fi

# Which of the four cases decided this merge-group run, if any: the two lines below name the job
# whose result decided it and which case it was, so the posted title and summary both say what
# decided it. A job's own result is read from JOB_STATUS rather than from the jobs route, which
# shows this job `in_progress` while this step runs.
#
# This job's own annotations and log are never read here, by this script or by the verdict it
# runs: they are not final while this step runs, so a lost runner's form, or an annotation still on
# its way, would read wrong. Its record in the jobs route (its status, steps and runner) is read,
# and a failure of it is a failure. The jobs record is kept for ci-ok-replace.sh's classes of the
# jobs that have ended and for the later verdict. A successful read is made once; a refused read
# leaves every reader without evidence, so each of them leaves the result as it ended.
jobs_file=$scratch/jobs.json
jobs_read=
read_jobs() {
  case $jobs_read in
    success) return 0 ;;
    refused) return 1 ;;
  esac
  local answer
  jobs_read=refused
  if ! answer=$(gh_read gh api --paginate \
    "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/jobs?per_page=30" --jq '.jobs[]'); then
    return 1
  fi
  jq -s . <<<"$answer" > "$jobs_file" || return 1
  jobs_read=success
}

# classify <job>: prints the class ci-ok-replace.sh's classify mode gives that job of this run
# (`success`, `outside` or `failure`, by its rows CL1 to CL10) and returns 0. It returns 1, having
# warned, when it gives none: the jobs read or one of its own reads refused at every attempt, a
# name it does not know, or a job that has not ended.
classify() {
  local line
  if ! read_jobs; then
    echo "::warning::GitHub refused the jobs of run $GITHUB_RUN_ID at every attempt gh-read.sh made, so $1 cannot be classed; it stands as it ended" >&2
    return 1
  fi
  if ! line=$("$script_dir/ci-ok-replace.sh" classify "$jobs_file" "$1") || [ "${line%%$'\t'*}" != "$1" ]; then
    echo "::warning::ci-ok-replace.sh gave no class for $1, so it stands as it ended" >&2
    return 1
  fi
  printf '%s\n' "${line#*$'\t'}"
}

# own_job: sets own to this job's record in the run's jobs: the one job on this job's runner
# (RUNNER_NAME) that has not completed, since a runner runs one job at a time and this one is in
# its report step. Returns 1, having warned once, when that record cannot be read.
own=
own_tried=
own_job() {
  [ -z "$own" ] || return 0
  [ -z "$own_tried" ] || return 1
  own_tried=true
  if ! read_jobs; then
    echo "::warning::GitHub refused the jobs of run $GITHUB_RUN_ID at every attempt gh-read.sh made, so this job's own steps cannot be read; its result stands as it ended" >&2
    return 1
  fi
  if [ -z "${RUNNER_NAME:-}" ]; then
    echo "::warning::ci-ok-report.sh has no RUNNER_NAME, so it cannot find this job among the run's jobs; its result stands as it ended" >&2
    return 1
  fi
  own=$(jq -c --arg runner "$RUNNER_NAME" \
    '[.[] | select(.runner_name == $runner and .status != "completed")] | if length == 1 then .[0] else empty end' "$jobs_file")
  if [ -z "$own" ]; then
    echo "::warning::run $GITHUB_RUN_ID lists no one unfinished job on runner $RUNNER_NAME, so this job's own steps cannot be read; its result stands as it ended" >&2
    return 1
  fi
}

# own_cancelled_outside: true when this cancelled job was cancelled from outside its run, as far
# as its steps tell while its log is not final: no step of it concluded `failure` before the
# cancel moment (CL6c), its limit is known (CL6b), and its run time to the cancel moment is under
# that limit (CL6). The moment is the end of its first step that concluded `cancelled`, or now
# while no step has. ci-ok-replace.sh's helpers read all three, as its classes do. It prints why
# it holds or does not.
own_cancelled_outside() {
  local name now limit seconds
  own_job || return 1
  name=$(jq -r .name <<<"$own")
  now=$(date -u +%s)
  if [ "$(replace_failed_before_cancel "$own" "$now")" != false ]; then
    echo "$name concluded a step failure before its cancel, a failure of the entry (CL6c), so its cancel is no cancel from outside its run"
    return 1
  fi
  if ! limit=$(replace_limit "$name"); then
    echo "::warning::ci-ok-replace.sh could not read the limit of $name off $workflow, so its cancel cannot be read as one from outside its run" >&2
    return 1
  fi
  if [ -z "$limit" ]; then
    echo "$name has no limit the workflow files give one job of that name, so its cancel is no cancel from outside its run (CL6b)"
    return 1
  fi
  seconds=$(replace_run_seconds "$own" "$now")
  if [ -z "$seconds" ] || [ "$seconds" -ge $((limit * 60)) ]; then
    echo "$name ran ${seconds:-an unknown number of} s to its cancel, against a limit of $limit minutes: its own limit (CL6), no cancel from outside its run"
    return 1
  fi
  echo "$name was cancelled $seconds s after it started, before its limit of $limit minutes, and no step of it concluded failure before the cancel: a cancel from outside its run (CL7), which decides nothing of the change. Nothing is posted from here, since its log is not final while this step runs; the ci-ok job's verdict reads that log once the job has ended and runs its work again"
}

# consumer_outside: true when this job ended on its wait's marker (CL9): UPSTREAM names the
# producer the wait ended on, one step of this job concluded `failure` (in a cancelled job, before
# the cancel), ci-ok-replace.sh reads that step's definition as a wait for the producer
# (replace_waits_for), and it classes the producer `outside`. A failed step that is no such wait
# is a failure of the change, whatever UPSTREAM says. It prints why it holds or does not.
consumer_outside() {
  local name failed step waits class
  [ -n "${UPSTREAM:-}" ] || return 1
  own_job || return 1
  name=$(jq -r .name <<<"$own")
  failed=$(jq '[(.steps // [])[] | select(.conclusion == "failure")] | length' <<<"$own")
  if [ "$failed" != 1 ]; then
    echo "$name ended on its wait's marker for $UPSTREAM, but $failed of its steps concluded failure, where the wait alone may (CL9), so it is no consumer cancelled from outside, upstream"
    return 1
  fi
  step=$(jq -r '[(.steps // [])[] | select(.conclusion == "failure")][0].name' <<<"$own")
  if ! waits=$(replace_waits_for "$name" "$step" "$UPSTREAM"); then
    echo "::warning::ci-ok-replace.sh could not read the definition of $name off $workflow, so its failed step \"$step\" cannot be read as its wait for $UPSTREAM" >&2
    return 1
  fi
  if [ "$waits" != true ]; then
    echo "$name ended on its wait's marker for $UPSTREAM, but its failed step \"$step\" is no wait for it (CL9), so it is no consumer cancelled from outside, upstream"
    return 1
  fi
  if [ "$JOB_STATUS" = cancelled ] && [ "$(replace_failed_before_cancel "$own" "$(date -u +%s)")" != true ]; then
    echo "$name ended on its wait's marker for $UPSTREAM, but its failed step came after its cancel, so it is no consumer cancelled from outside, upstream (CL9)"
    return 1
  fi
  if ! class=$(classify "$UPSTREAM"); then
    echo "$name ended on its wait's marker for $UPSTREAM, which ci-ok-replace.sh could not class, so it is no consumer cancelled from outside, upstream"
    return 1
  fi
  if [ "$class" != outside ]; then
    echo "$name ended on its wait's marker for $UPSTREAM, which ci-ok-replace.sh classes $class, not cancelled from outside its run, so it is no consumer cancelled from outside, upstream (CL9)"
    return 1
  fi
  echo "$name ended $JOB_STATUS on its wait's marker for $UPSTREAM, which ci-ok-replace.sh classes cancelled from outside its run: this job is cancelled from outside, upstream (CL9), which decides nothing of the change. Nothing is posted from here, and the ci-ok job's verdict runs the producer's work, this job's among it, again"
}

# The steps that a lost leg makes fail in the job that runs after a failed need (CL9b):
# dispatch-browser.yaml's merge job, whose merge of the legs' blob reports, reading one and verdict
# step name a leg that sent no report or a need that did not succeed.
lost_leg_steps='["Merge the legs'\'' blob reports into one report", "Reading one, the rows", "Fail when a leg failed or the merged report holds a failed row"]'

# merge_outside: true when this job runs after a failed need (ci-ok-replace.sh's definition of it
# says so) and its failure follows only from lost legs (CL9b): its only failed steps are among
# lost_leg_steps, its merged report ($RUNNER_TEMP/report.json) holds no failed row or does not
# exist, and each job it needs that ended neither `success` nor `skipped` is classed `outside`,
# one at least. Its own log and annotations are not final while this step runs, so it reads
# neither: the verdict reads its whole log once it has ended. It prints why it holds or does not.
merge_outside() {
  local name def caller needs leaves leaf leaf_def class lost=0
  own_job || return 1
  name=$(jq -r .name <<<"$own")
  if ! def=$(replace_def "$name"); then
    echo "::warning::ci-ok-replace.sh could not read the definition of $name off $workflow, so its failure cannot be read as one that follows only from lost legs" >&2
    return 1
  fi
  [ "$(jq -r 'if . == null then false else .after_failed_need == true and .caller != null end' <<<"${def:-null}")" = true ] || return 1
  caller=$(jq -r .caller <<<"$def")
  needs=$(jq -c '.needs // []' <<<"$def")
  if ! jq -e --argjson allowed "$lost_leg_steps" \
    '[(.steps // [])[] | select(.conclusion == "failure") | .name] | length > 0 and all(.[]; IN($allowed[]))' <<<"$own" > /dev/null; then
    echo "$name runs after a failed need, but it has a failed step that no lost leg makes fail, so its failure does not follow only from lost legs (CL9b)"
    return 1
  fi
  if [ -z "${RUNNER_TEMP:-}" ] || { [ -e "$RUNNER_TEMP/report.json" ] &&
    ! jq -e '.stats.unexpected == 0' "$RUNNER_TEMP/report.json" > /dev/null 2>&1; }; then
    echo "$name's merged report ${RUNNER_TEMP:-<no RUNNER_TEMP>}/report.json holds a failed row, or cannot be read, so its failure does not follow only from lost legs (CL9b)"
    return 1
  fi
  leaves=$(jq -r --arg caller "$caller" --argjson own "$(jq .id <<<"$own")" \
    '.[] | select(.id != $own and (.name | startswith($caller + " / ")) and .conclusion != "success" and .conclusion != "skipped") | .name' "$jobs_file")
  while IFS= read -r leaf; do
    [ -n "$leaf" ] || continue
    if ! leaf_def=$(replace_def "$leaf") || [ -z "$leaf_def" ]; then
      echo "$name runs after $leaf, which ci-ok-replace.sh finds no one definition of, so its failure cannot be read as one that follows only from lost legs"
      return 1
    fi
    jq -e --argjson needs "$needs" '.id | IN($needs[])' <<<"$leaf_def" > /dev/null || continue
    if ! class=$(classify "$leaf") || [ "$class" != outside ]; then
      echo "$name needs $leaf, which ci-ok-replace.sh classes ${class:-with no class}, not cancelled from outside its run, so its failure does not follow only from lost legs (CL9b)"
      return 1
    fi
    lost=$((lost + 1))
  done <<<"$leaves"
  if [ "$lost" -eq 0 ]; then
    echo "$name runs after a failed need, but no job it needs ended other than success or skipped, so its failure does not follow only from lost legs (CL9b)"
    return 1
  fi
  echo "$name ended failure only on the steps a lost leg makes fail, with no failed row in its merged report, and each of the $lost jobs it needs that did not succeed is classed cancelled from outside its run: its failure follows only from lost legs (CL9b), which decides nothing of the change. Nothing is posted from here; the ci-ok job's verdict reads this job's whole log once it has ended and runs its caller's work again"
}

decided_job=$JOB
decided_by=
held=
if [ "$EVENT" = merge_group ]; then
  case $JOB_STATUS in
    failure)
      if consumer_outside || merge_outside; then
        held=true
      else
        decided_by="whose failure decides this merge-group run, posted from this job rather than from the ci-ok job at the end of the run"
      fi
      ;;
    cancelled)
      if own_cancelled_outside || consumer_outside; then
        held=true
      else
        decided_by="whose cancellation decides this merge-group run, posted from this job rather than from the ci-ok job at the end of the run"
      fi
      ;;
  esac
  # changes is read only when this job's own result decided nothing, so a job that failed on its
  # own beside a lost changes posts at once.
  if [ -z "$decided_by" ] && [ -z "$held" ]; then
    case $changes_result in
      failure | cancelled)
        if class=$(classify changes) && [ "$class" = outside ]; then
          echo "changes ended $changes_result on this merge-group run, and ci-ok-replace.sh classes it cancelled from outside its run or lost with its runner (CL7, CL8), not a failure of the change. Nothing is posted from here, and the ci-ok job's verdict runs the group's whole work again"
          held=true
        elif [ "$changes_result" = failure ]; then
          decided_job=changes
          decided_by="reporting after changes failed, which decides this merge-group run: the verdict goes up from this job rather than from the ci-ok job at the end of the run"
        else
          decided_job=changes
          decided_by="reporting after changes was cancelled, which decides this merge-group run: the verdict goes up from this job rather than from the ci-ok job at the end of the run"
        fi
        ;;
    esac
  fi
fi
if [ -n "$held" ]; then
  exit 0
fi
if [ -z "$decided_by" ]; then
  echo "$JOB ended $JOB_STATUS on a $EVENT run, which this job decides nothing of; the ci-ok job posts this run's verdict"
  exit 0
fi

# ci-ok-classes.sh writes its own reason on stderr, which reaches the log above this line.
if ! classes=$("$script_dir/ci-ok-classes.sh" "$workflow"); then
  echo "::error::ci-ok-report.sh could not read ci-ok's classes off $workflow"
  exit 1
fi
selected_by=$(jq -c .selected_by <<<"$classes")
pull_request_only=$(jq -c .pull_request_only <<<"$classes")
merge_group_only=$(jq -c .merge_group_only <<<"$classes")
always_run=$(jq -c .always_run <<<"$classes")

# A job's result is its caller's result over every job the route lists under its name, taken by
# `.github/scripts/ci-ok.jq#ended` as ci-ok.sh takes a replaced job's, once every one of them has
# completed.
read -r -d '' program <<'JQ' || true
include "ci-ok";
def mine($job): [$jobs[] | select(of_job($job))];
def completed($job):
  mine($job) as $mine
  | if ($mine | length) > 0 and all($mine[]; .status == "completed") then [$mine[].conclusion] | ended
    else null end;
def live($job): [mine($job)[] | select(.status != "completed") | .status] | first // "unlisted";
{changes: $changes}
+ ([$always[] | select(. != "changes") | {key: ., value: {result: (completed(.) // live(.))}}] | from_entries)
+ ([$map | keys_unsorted[] | {key: ., value: {result: (completed(.) // live(.))}}] | from_entries)
JQ
if read_jobs; then
  needs=$(jq -n -L "$script_dir" --argjson jobs "$(jq -c '[.[] | {name, status, conclusion}]' "$jobs_file")" --argjson changes "$CHANGES" \
    --argjson map "$selected_by" --argjson always "$always_run" "$program")
else
  echo "::warning::GitHub refused this run's job list at every attempt gh-read.sh made, and this merge-group run is already decided: every other job is read as unread, because this run's verdict is failing whatever those jobs go on to do and a group with no ci-ok at all holds the queue for 180 minutes"
  needs=$(jq -n --argjson changes "$CHANGES" --argjson map "$selected_by" --argjson always "$always_run" \
    '{changes: $changes}
     + ([$always[] | select(. != "changes") | {key: ., value: {result: "unread"}}] | from_entries)
     + ([$map | keys_unsorted[] | {key: ., value: {result: "unread"}}] | from_entries)')
fi
# This job's own result, which the jobs route cannot give while this step is running.
needs=$(jq --arg job "$JOB" --arg status "$JOB_STATUS" '.[$job].result = $status' <<<"$needs")

summary=$scratch/summary.md
# The verdict judges JOB by this job's job.status above, which is this job's own result alone, and
# its lost-runner reading (ci-ok.sh asks runner-shutdown.sh about each failed job) is handed the
# run's jobs without the jobs listed under JOB. This job's own annotations and log are not final
# while this step runs, and a job beside it that lost its runner says nothing of this job's
# failure, so no record of JOB is read there and JOB's failure stands. With no jobs read, that file
# is never written, so runner-shutdown.sh warns that it holds no array of the run's jobs, a warning
# the verdict and the posted summary carry, reads nothing and leaves every failure standing.
lost_runner_jobs=$scratch/lost-runner-jobs.json
if [ "$jobs_read" = success ]; then
  jq -c -L "$script_dir" --arg job "$JOB" 'include "ci-ok"; map(select(of_job($job) | not))' \
    "$jobs_file" > "$lost_runner_jobs"
fi
status=0
verdict=$(NEEDS=$needs EVENT=$EVENT SELECTED_BY=$selected_by ALWAYS_RUN=$always_run \
  PULL_REQUEST_ONLY=$pull_request_only MERGE_GROUP_ONLY=$merge_group_only RUNNER_SHUTDOWN_JOBS=$lost_runner_jobs \
  "$script_dir/ci-ok.sh" 2>&1) || status=$?
echo "$verdict"
if [ "$status" -eq 0 ]; then
  conclusion=success
  title="Every job changes selected succeeded"
else
  conclusion=failure
  title=$(grep -m1 '^::error::' <<<"$verdict" | sed 's/^::error:://' | cut -c1-200 || true)
  title=${title:-ci-ok.sh failed}
fi
# The title names the job whose result decided the run, which is the one thing a person reading
# the check beside the merge box needs and the summary below says at length: on such a run most
# jobs never ran, so the verdict alone reads as if ci-ok judged a whole run.
title=$(cut -c1-200 <<<"$decided_job decided this merge-group run: $title")
{
  echo "Decided by $JOB, $decided_by ([run]($GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID))."
  echo
  echo '```text'
  echo "$verdict"
  echo '```'
} >"$summary"
CHECK_NAME=ci-ok CONCLUSION=$conclusion TITLE=$title SUMMARY_FILE=$summary \
  DETAILS_URL=$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID \
  EXTERNAL_ID=ci-ok-post:$GITHUB_RUN_ID \
  "$script_dir/post-check-run.sh"
