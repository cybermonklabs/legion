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
# ended; .github/ci-notes/ci.md#the-verdict-one-of-the-checks-mains-ruleset-requires-of-this-router
# measures that wait.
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
# leaves the jobs that need its plan unrun and the group untested. On every other run, on a
# merge-group run nothing has decided yet, and on one whose group stands behind the front, this
# script prints what it saw and exits 0: the ci-ok job posts that run's verdict. A pull request
# needs no early post, since no queue holds it and its run is cancelled by the next push.
#
# One failure of those four is no decision at all: a job whose runner was shut down under it
# (GitHub reports it `failure`, and its check run carries the runner's "has received a shutdown
# signal" annotation beside exit code 143) was killed by the platform rather than by the change,
# so this script posts nothing and the group is left to the rest of the run. runner-shutdown.sh
# holds that reading, and ci-ok.sh reads such a job as cancelled when the ci-ok job reaches this
# run's verdict at the end of it. A read GitHub refuses leaves the failure a failure and the
# post is made, as every other refusal here prefers the failing verdict.
#
# A decided run is read once before the post, so the check's summary names every job's result: the
# run's jobs route (the latest attempt's, as GitHub lists them), where a job GitHub shows
# completed stands at its conclusion, a matrix's jobs (`<job> (<entry>)`) and a called workflow's
# jobs (`<job> / <its job>`) together, one still queued or running at that status (`queued`,
# `in_progress`), and one the route does not list at all as `unlisted`. The reporting job is the
# one exception: the route shows it `in_progress`, because this step is still running, so its own
# JOB_STATUS stands for it. Nothing but a success is a success there, so ci-ok.sh's verdict is
# failure, which is right: a job that did not succeed fails ci-ok, and the group this run tests
# cannot merge.
#
# The read takes 30 jobs to a page and follows every page (`--paginate`). A run of ci.yaml can have
# more than 100 jobs: run 46179591750, a pull request labelled full-ci, had 122. Read on 2026-11-28,
# this route at 100 to a page answered HTTP 502 after 11 s on both tries, and at 30 to a page each
# of its five pages answered in 0.9 to 4.9 s.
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
# The verdict is ci-ok.sh's, over the NEEDS this script builds: `changes`' result as
# `toJSON(needs.changes)` gave it to the reporting job, and every other job's result as above.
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
#   HEAD_SHA           the commit ci-ok is for (post-check-run.sh), and the commit whose check
#                      runs runner-shutdown.sh reads.
#   BASE_SHA, BASE_REF the merge group's parent commit and the queue's branch
#                      (`github.event.merge_group.base_sha` and `.base_ref`); a merge_group run
#                      needs both, and every other run reads neither.
#   GITHUB_REPOSITORY, GITHUB_RUN_ID, GITHUB_SERVER_URL, as Actions sets them, and RUNNER_NAME,
#                      the runner of this step, by which the jobs route names this job's own
#                      matrix entry, still running, so the verdict names the leg that failed.
#   CI_OK_WORKFLOW     optional: the router's file, .github/workflows/ci.yaml beside this script
#                      by default (the copy of the commit the run checked out). ci-ok-classes.sh
#                      reads the jobs ci-ok holds to success off it (always_run and same_head:
#                      a merge group is no skip run, so ci-ok holds both to success there), and
#                      the jobs a start gate starts (planned), which CHANGES' outputs hold to
#                      success or to a skip; they are handed to ci-ok.sh, each job with its
#                      entries that did not succeed.
#
# Run from anywhere: JOB=... JOB_STATUS=... CHANGES=... EVENT=... HEAD_SHA=... \
#   BASE_SHA=... BASE_REF=... .github/scripts/ci-ok-report.sh
# Its tests are in ci-ok-report.test.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
workflow=${CI_OK_WORKFLOW:-$script_dir/../workflows/ci.yaml}
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"
# shellcheck source=.github/scripts/runner-shutdown.sh
source "$script_dir/runner-shutdown.sh"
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
  case "$JOB_STATUS/$(jq -r .result <<<"$CHANGES")" in
    failure/* | cancelled/* | */failure | */cancelled)
      if ! front_of_queue; then
        echo "$JOB ended $JOB_STATUS (changes ended $(jq -r .result <<<"$CHANGES")) on a merge-group run whose group stands behind the front of the queue: its base $BASE_SHA is not $tip, the tip of $BASE_REF. The queue takes its pull request out only once the groups in front of it have ended, and an early post would let the queue build another group on this one, so nothing is posted from here; the ci-ok job reaches this run's verdict at the end of the run and holds a failing one until the group is the front"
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
# A failure a runner shutdown caused is the one that decides nothing: the platform took the
# machine away under the job, so the group is left to the rest of the run and to the ci-ok job's
# verdict, which reads that job as cancelled. The job whose own runner was shut down rarely
# reaches this step at all — the steps after the kill are skipped, as the `Apply` step of the
# job in runner-shutdown.sh's header was — so the case that reaches it is `changes`, whose
# result the reporting job is handed; both are read the same way all the same.
shutdown_killed() { # shutdown_killed <job>: true when that job's failure was a runner shutdown
  local kills
  # A refused read is not a kill: runner_shutdown_kills has warned, and the failure stands.
  kills=$(runner_shutdown_kills "$1") || return 1
  [ -n "$kills" ]
}
decided_job=$JOB
decided_by=
shutdown_job=
if [ "$EVENT" = merge_group ]; then
  case $JOB_STATUS in
    failure)
      if shutdown_killed "$JOB"; then
        shutdown_job=$JOB
      else
        decided_by="whose failure decides this merge-group run, posted from this job rather than from the ci-ok job at the end of the run"
      fi
      ;;
    cancelled) decided_by="whose cancellation decides this merge-group run, posted from this job rather than from the ci-ok job at the end of the run" ;;
  esac
  if [ -z "$decided_by" ] && [ -z "$shutdown_job" ]; then
    case $(jq -r .result <<<"$CHANGES") in
      failure)
        if shutdown_killed changes; then
          shutdown_job=changes
        else
          decided_job=changes
          decided_by="reporting after changes failed, which decides this merge-group run: the verdict goes up from this job rather than from the ci-ok job at the end of the run"
        fi
        ;;
      cancelled)
        decided_job=changes
        decided_by="reporting after changes was cancelled, which decides this merge-group run: the verdict goes up from this job rather than from the ci-ok job at the end of the run"
        ;;
    esac
  fi
fi
if [ -n "$shutdown_job" ]; then
  echo "$shutdown_job ended failure on this merge-group run only because its runner was shut down: its check run carries the runner's \"has received a shutdown signal\" annotation and exit code 143, which is the platform killing the job rather than a verdict on the change. Nothing is posted from here, and the ci-ok job posts this run's verdict at the end of the run, where that job reads as cancelled"
  exit 0
fi
if [ -z "$decided_by" ]; then
  echo "$JOB ended $JOB_STATUS on a $EVENT run, which this job decides nothing of; the ci-ok job posts this run's verdict"
  exit 0
fi

# ci-ok-classes.sh writes its own reason on stderr, which reaches the log above this line.
if ! classes=$("$script_dir/ci-ok-classes.sh" "$workflow"); then
  echo "::error::ci-ok-report.sh could not read the jobs ci-ok holds to success off $workflow"
  exit 1
fi
always_run=$(jq -c .always_run <<<"$classes")
same_head=$(jq -c .same_head <<<"$classes")
planned=$(jq -c '.planned // {}' <<<"$classes")
accounted=$(jq -c --argjson same "$same_head" --argjson planned "$planned" '. + $same + ($planned | keys_unsorted)' <<<"$always_run")

# A job's own check runs: its own name, a matrix's `<job> (<entry>)` and a called workflow's
# `<job> / <its job>`. A job that ended otherwise than success or skipped carries its entries that
# did, `<job> (<entry>)`, so the verdict names the failed leg; the reporting job's own entry is the
# one still running on this step's runner (RUNNER_NAME), whose result is JOB_STATUS. `changes`
# keeps the result CHANGES gives it and carries its entries off the same read, so ci-ok.sh reads
# this run's jobs no second time for them.
read -r -d '' program <<'JQ' || true
def mine($job): [$jobs[] | select(.name == $job or (.name | startswith($job + " (")) or (.name | startswith($job + " / ")))];
def ended($job):
  mine($job) as $mine
  | if ($mine | length) > 0 and all($mine[]; .status == "completed") then
      [$mine[].conclusion]
      | if any(. == "success" or . == "skipped" or . == "cancelled" | not) then "failure"
        elif any(. == "cancelled") then "cancelled"
        elif any(. == "success") then "success"
        else "skipped" end
    else null end;
def live($job): [mine($job)[] | select(.status != "completed") | .status] | first // "unlisted";
def entries($job):
  [mine($job)[] | select(.name | startswith($job + " ("))
   | select((.status == "completed" and .conclusion != "success" and .conclusion != "skipped")
            or ($job == $self and $status != "success" and .status != "completed" and .runner_name == $runner))
   | .name];
{changes: ($changes + {entries: entries("changes")})}
  + ([$accounted[] | select(. != "changes") | {key: ., value: {result: (ended(.) // live(.)), entries: entries(.)}}] | from_entries)
JQ
if jobs=$(gh_read gh api --paginate \
  "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/jobs?per_page=30" \
  --jq '.jobs[] | {name, status, conclusion, runner_name}'); then
  needs=$(jq -n --argjson jobs "$(jq -s . <<<"$jobs")" --argjson changes "$CHANGES" \
    --argjson accounted "$accounted" --arg self "$JOB" --arg status "$JOB_STATUS" --arg runner "${RUNNER_NAME:-}" "$program")
else
  echo "::warning::GitHub refused this run's job list at every attempt gh-read.sh made, and this merge-group run is already decided: every other job is read as unread, because this run's verdict is failing whatever those jobs go on to do and a group with no ci-ok at all holds the queue for 180 minutes"
  needs=$(jq -n --argjson changes "$CHANGES" --argjson accounted "$accounted" \
    '{changes: $changes}
     + ([$accounted[] | select(. != "changes") | {key: ., value: {result: "unread"}}] | from_entries)')
fi
# This job's own result, which the jobs route cannot give while this step is running.
needs=$(jq --arg job "$JOB" --arg status "$JOB_STATUS" '.[$job].result = $status' <<<"$needs")

summary=$(mktemp)
trap 'rm -f "$summary"' EXIT
status=0
verdict=$(NEEDS=$needs EVENT=$EVENT ALWAYS_RUN=$always_run SAME_HEAD=$same_head PLANNED=$planned "$script_dir/ci-ok.sh" 2>&1) || status=$?
echo "$verdict"
if [ "$status" -eq 0 ]; then
  conclusion=success
  title="Every job succeeded"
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
