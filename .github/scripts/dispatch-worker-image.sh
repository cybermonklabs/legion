#!/usr/bin/env bash
# Builds the worker image of an e2e.yaml run's head before a kind proof reads it, or waits on a
# build of that head already started: reads worker-image.yaml's dispatched runs of SHA, validates
# every page against total_count, and waits on a success, else the oldest queued or in progress; when
# there is none, dispatches .github/workflows/worker-image.yaml on REF. Its build job builds and
# probes REF's head and its push job pushes it, or its build job keeps the image its
# ghcr.io/cybermonklabs/legion-worker:sha-<12 hex> tag already names and its push job skips. It
# prints which run it took, the reused or the dispatched one, with its id and URL, reads that run
# once to hold it to SHA, then reads the run's jobs until its push job completes, or its build job
# completes without success, and exits 0 when the push job succeeded, or skipped after the build
# job's success, printing the jobs' URLs and the run's.
# The proof does not wait for the run's attest job, which gives it nothing it reads.
# A commit's builds share one group, so a build job that has not started can wait there behind
# another run's build of SHA past the step's limit, and that run completes only after its attest
# job. So once the run's jobs list a build job that has not started, it reads the list again, and
# a run there completed with success ends the wait with exit 0, naming that run; else the list
# names the holder, the oldest run there queued or in progress that it has not waited on, and
# later rounds read the holder's jobs instead of the list, since a successful push job of SHA
# pushed its image, and a build job of SHA that kept its image left the push job skipped. The
# holder's build need not hold the group: a build job queued for a runner holds its commit's
# group, so while this job's own build waits for a runner, the holder's can wait behind it. The
# holder's push job's success, or its skip after the holder's build job's success, ends the wait
# with exit 0, whatever the holder's own status, naming the holder and that job, and the end of
# either job without success, or jobs that list no build job, send it back to the list.
# GitHub cancels a commit's pending build when a newer run of the commit queues its own, so when
# the build job completes cancelled, it reads that list again, up to MOVE_READS reads WAIT_SECONDS
# apart, until one names a run it has not waited on that completed with success or is queued or in
# progress (a failed or cancelled run does not stop it), and ends the wait at a success there, as
# above, or else waits instead on the oldest such run queued or in progress, naming both runs, up
# to MOVES_MAX times; it dispatches nothing more then.
# e2e.yaml's head-worker-image job runs it when the select job writes head_worker_image=true, and
# the proof job waits for that job.
# why: .github/ci-notes/ci-job-worker-image.md#why-a-kind-proof-dispatches-the-build-of-its-own-head-first
#
# Its inputs, from the step's env:
#   GH_TOKEN           the job's github.token, with `actions: write`, which the dispatch needs.
#   GITHUB_REPOSITORY  owner/repo, as Actions sets it.
#   REF                the branch the e2e run was dispatched on (github.ref_name).
#   SHA                the commit the e2e run checks out (github.sha): the commit whose image the
#                      proof reads.
#   WAIT_SECONDS       optional: seconds between two reads of the run's jobs, and between two
#                      reads of the list after a cancelled build job, 30 by default (the tests
#                      set 0).
#   NEW_RUN_WAIT_SECONDS optional: seconds between two reads of a run it dispatched, or of that
#                      run's jobs, that GitHub answered 404, 10 by default (the tests set 7).
#   GH_RETRY_SECONDS   optional: gh-read.sh's pause before a refused read is made again.
#
# It prints one ::error:: line and exits 1 when:
#   * every read of worker-image.yaml's initial runs of SHA is refused, or their list is incomplete,
#     capped or otherwise invalid (it then dispatches nothing),
#   * the dispatch call fails,
#   * GitHub's answer to the dispatch names no run (no workflow_run_id),
#   * the run builds a commit other than SHA, at its first read,
#   * every read of the run is refused,
#   * GitHub answers 404 to each of the four first reads of a run it dispatched, or to each of the
#     four first reads of that run's jobs,
#   * every read of the run's jobs is refused,
#   * the run's build job completes with any conclusion but success, cancelled included when
#     MOVE_READS reads of the list after it hold no other run to wait on,
#   * the run's push job completes with any conclusion but success or skipped,
#   * GitHub refuses every read of that list read again after a cancelled build job, or while the
#     build job has not started, or every read of the holder's jobs,
#   * a later list of runs is incomplete, capped or otherwise invalid (it stops without retrying),
#   * the build jobs of MOVES_MAX + 1 runs it waited on each complete cancelled,
#   * the run completes while its jobs list no build job, so with no result of that job,
#   * or the run completes while its jobs list a successful build job and no push job, so with no
#     result of the push job.
#
# It sends the dispatch once, through gh-read.sh's gh_wait_reset, and reads the list of runs, the
# run and the run's jobs through gh_read, which ends a read at a 404. GitHub can answer 404 for a
# run it has just created, so the first read of a run it dispatched, and the first read of that
# run's jobs, each read again through a 404, up to four reads NEW_RUN_WAIT_SECONDS apart; any other
# 404, a reused run's or one it moved to included, ends the script. Each round of the wait that
# does not read the build job completed cancelled makes at most two calls: the read of the run's
# jobs, then, while they list no build job, or a successful build job and no push job, a read of
# the run, or, while they list a build job that has not started, a read of the list of runs while
# it knows no holder, else a read of the holder's jobs. A round that reads the build job completed
# cancelled makes the read of the run's jobs, then, after each of the first MOVES_MAX cancelled
# build jobs, 1 to MOVE_READS reads of that list, WAIT_SECONDS apart, and one read of the run it
# moves to when it moves; after one more cancelled build job it reads the list no more. The step's
# timeout-minutes bounds the wait.
#
# Run from anywhere: GH_TOKEN=... GITHUB_REPOSITORY=... REF=... SHA=...
#   .github/scripts/dispatch-worker-image.sh
# Its tests are in dispatch-worker-image.test.sh, which a test leg of ci.yaml runs.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

for input in GH_TOKEN GITHUB_REPOSITORY REF SHA; do
  if [ -z "${!input:-}" ]; then
    echo "::error::dispatch-worker-image.sh needs $input in its environment"
    exit 1
  fi
done
WAIT_SECONDS=${WAIT_SECONDS:-30}
# GitHub can answer 404 for 0.3-1.6 s after a dispatch, and the read 10 s later finds the run: 4
# reads 10 s apart leave 30 s for it.
NEW_RUN_WAIT_SECONDS=${NEW_RUN_WAIT_SECONDS:-10}
NEW_RUN_READS=4
# How many reads a 404 at the first read of the run, and at the first read of its jobs, may take:
# NEW_RUN_READS for a run this script dispatched, until its jobs are first read; 1 for a reused one
# and for one it moved to.
new_run_reads=1
# A pending build is cancelled only when a newer build of its commit is queued, and each of the 4
# proofs .github/e2e-scripts.json marks head_worker_image dispatches one build at most: of one
# wave of their builds, a job can wait on at most 3 that get cancelled.
MOVES_MAX=3
# 7 reads WAIT_SECONDS apart span 180 s at 30: over twice the 79 s GitHub's list has lagged a run.
MOVE_READS=7
# The runs this script waited on, in turn: the reused or dispatched one, then each it moved to.
followed=()
# The holder: the oldest run of SHA the list names queued or in progress that the script has not
# waited on, taken while the build job of run run_id has not started, as "<id> <html_url>", or
# nothing while the script knows none. Its build need not hold the commit's group, which run
# run_id's own build holds while it waits for a runner; a successful push job of SHA pushed its
# image, and a build job of SHA that kept its image left its push job skipped.
holder=''
# The jq filter of a read of a run's jobs: a line "<name> <status> <conclusion> <id> <html_url>"
# for each build and push job, which jobs_of reads.
JOBS_FILTER='.jobs[] | select(.name == "build" or .name == "push") | "\(.name) \(.status) \(.conclusion) \(.id) \(.html_url)"'

# jobs_of <lines>: sets build and push to the "<status> <conclusion> <id> <html_url>" of the first
# build job and the first push job that JOBS_FILTER's lines name, each empty where they name none.
jobs_of() {
  local name rest
  build='' push=''
  while read -r name rest; do
    case $name in
      build) [ -n "$build" ] || build=$rest ;;
      push) [ -n "$push" ] || push=$rest ;;
    esac
  done <<<"$1"
}

# read_run <var> <reads> <what> <command>...: sets <var> to what gh_read <command>... printed and
# returns gh_read's status. With <reads> above 1, a read gh_read ends on a 404 (its status 77, and
# gh's words "(HTTP 404)") is made again, up to <reads> reads NEW_RUN_WAIT_SECONDS apart, and a 404
# at the last of them prints one ::error:: line naming <what> and exits 1.
read_run() {
  local var=$1 reads=$2 what=$3 n=1 output status=0 words
  shift 3
  if [ "$reads" -le 1 ]; then
    output=$(gh_read "$@") || status=$?
    printf -v "$var" '%s' "$output"
    return "$status"
  fi
  words=$(mktemp)
  while :; do
    status=0
    output=$(gh_read "$@" 2> "$words") || status=$?
    cat "$words" >&2
    if [ "$status" -ne 77 ] || ! grep -qF '(HTTP 404)' "$words"; then
      break
    fi
    if [ "$n" -eq "$reads" ]; then
      rm -f "$words"
      echo "::error::GitHub answered 404 (Not Found) to each of $reads reads of $what, over $(((reads - 1) * NEW_RUN_WAIT_SECONDS)) s (see gh's errors above). GitHub can answer 404 for a run it has just created, but this one still did after that wait, so this job cannot read it, and the kind proof does not start. Dispatch e2e.yaml again."
      exit 1
    fi
    echo "GitHub answered 404 (Not Found) to read $n of $reads of $what, as it can for a run it has just created; reading it again in $NEW_RUN_WAIT_SECONDS s"
    sleep "$NEW_RUN_WAIT_SECONDS"
    n=$((n + 1))
  done
  rm -f "$words"
  printf -v "$var" '%s' "$output"
  return "$status"
}

# find_run [<note>]: reads worker-image.yaml's dispatched runs of SHA, validates every page against
# total_count, and prints each run listed, newest first as GitHub lists them, with its status and
# conclusion, <note> naming the read. Of the runs this script has not waited on yet, sets success_run
# to one completed with success and live_run to the oldest queued or in progress, each as
# "<id> <html_url>" or nothing when there is none. An invalid list exits 1 without retrying;
# when GitHub refuses every read, returns gh_read's status.
# why: .github/ci-notes/ci-job-worker-image.md#why-a-kind-proof-dispatches-the-build-of-its-own-head-first
find_run() {
  local pages runs id status conclusion html_url listed=''
  success_run='' live_run=''
  pages=$(gh_read gh api --paginate \
    "repos/$GITHUB_REPOSITORY/actions/workflows/worker-image.yaml/runs?event=workflow_dispatch&head_sha=$SHA&per_page=100") || return
  if ! runs=$(jq -sr -L "$script_dir" '
    include "workflow-run-pages";
    complete_workflow_runs | "\(.id) \(.status) \(.conclusion) \(.html_url)"' <<<"$pages"); then
    echo "::error::Cannot use worker-image.yaml's dispatched runs of $SHA: the workflow-run list is incomplete or invalid (see the completeness error above). This job dispatches no further build."
    exit 1
  fi
  # GitHub lists the newest run first, so this walks the list from its oldest run.
  while read -r id status conclusion html_url; do
    if [ -z "$id" ]; then
      continue
    fi
    listed="$id ($status, $conclusion)${listed:+, $listed}"
    if [[ " ${followed[*]} " == *" $id "* ]]; then
      continue
    fi
    if [ "$status $conclusion" = "completed success" ]; then
      success_run="$id $html_url"
    elif [ -z "$live_run" ] && { [ "$status" = queued ] || [ "$status" = in_progress ]; }; then
      live_run="$id $html_url"
    fi
  done <<<"$(tac <<<"$runs")"
  echo "worker-image.yaml's dispatched runs of $SHA${1:+ ($1)}, newest first: ${listed:-none}"
}

# take_run: reads run run_id once, through read_run, to hold it to SHA, and sets url to its
# html_url; prints one ::error:: line and exits 1 when GitHub refuses every read of it or it builds
# another commit.
take_run() {
  if ! read_run run "$new_run_reads" "worker-image.yaml run $run_id, which this job dispatched" \
    gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run_id" --jq '"\(.head_sha) \(.html_url)"'; then
    echo "::error::GitHub refused every read of worker-image.yaml run $run_id (see gh's error above). This job cannot tell whether the run built $SHA."
    exit 1
  fi
  read -r head url <<<"$run"
  if [ "$head" != "$SHA" ]; then
    echo "::error::worker-image.yaml run $run_id ($url) builds $head, not $SHA, which this e2e run checks out. $REF moved after this e2e run started. Dispatch e2e.yaml again at the new head of $REF."
    exit 1
  fi
}

# take_success <how run run_id stands>: prints that run success_run, a dispatched run of SHA this
# script has not waited on, completed with success, so its push job pushed SHA's image or its
# build job kept it, and exits 0.
take_success() {
  local id html_url
  read -r id html_url <<<"$success_run"
  echo "worker-image.yaml run $id is a successful build of $SHA in another run: it completed with success, so its build job built and probed the image of $SHA and its push job pushed it, or its build job kept the image its tag already names, and this job waits no more on run $run_id, $1: $html_url"
  exit 0
}

# read_holder: reads the jobs of run holder once, through gh_read. A successful push job of that
# run pushed SHA's image, and a push job skipped after a successful build job left the image that
# build job kept, whatever the run's own status, so it then prints that run and job and exits 0; a
# build or push job that completed otherwise, or jobs that list no build job, forget the holder, so
# the next round reads the list again; a build or push job not completed, or a successful build job
# with no push job listed yet, is added to waiting.
read_holder() {
  local id html_url jobs build push status conclusion job_id job_url push_status push_conclusion push_id push_url
  read -r id html_url <<<"$holder"
  if ! jobs=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$id/jobs?per_page=100" --jq "$JOBS_FILTER"); then
    echo "::error::GitHub refused every read of the jobs of worker-image.yaml run $id ($html_url) (see gh's error above), the oldest dispatched build of $SHA listed that is queued or in progress and that this job has not waited on, while $waiting, so this job cannot tell whether that run pushed the image of $SHA. The kind proof does not start."
    exit 1
  fi
  jobs_of "$jobs"
  if [ -z "$build" ]; then
    echo "the jobs of worker-image.yaml run $id list no build job; this job reads the list of runs of $SHA again in the next round: $html_url"
    holder=''
    return
  fi
  read -r status conclusion job_id job_url <<<"$build"
  if [ "$status" != completed ]; then
    waiting="$waiting, and run $id's build job $job_id is $status: $job_url"
    return
  fi
  if [ "$conclusion" != success ]; then
    echo "the build job $job_id of worker-image.yaml run $id completed with conclusion $conclusion, not success: $job_url; this job reads the list of runs of $SHA again in the next round"
    holder=''
    return
  fi
  if [ -z "$push" ]; then
    waiting="$waiting, and run $id's build job $job_id succeeded and its jobs list no push job yet: $job_url"
    return
  fi
  read -r push_status push_conclusion push_id push_url <<<"$push"
  case "$push_status $push_conclusion" in
    "completed success")
      echo "worker-image.yaml run $id's push job $push_id pushed the image of $SHA, which its build job $job_id built and probed: $push_url"
      echo "run $id is a run of $SHA whose push job succeeded, so this job waits no more on run $run_id, whose build job has not started, nor on run $id's attest job, which gives the proof nothing it reads; the run: $html_url"
      exit 0
      ;;
    "completed skipped")
      echo "worker-image.yaml run $id's build job $job_id kept the image its tag already names, so its push job skipped: $job_url"
      echo "run $id is a run of $SHA whose build job kept the image its tag already names, so this job waits no more on run $run_id, whose build job has not started; the run: $html_url"
      exit 0
      ;;
    "completed "*)
      echo "the push job $push_id of worker-image.yaml run $id completed with conclusion $push_conclusion, not success: $push_url; this job reads the list of runs of $SHA again in the next round"
      holder=''
      return
      ;;
  esac
  waiting="$waiting, and run $id's build job $job_id succeeded and its push job $push_id is $push_status: $push_url"
}

if ! find_run; then
  echo "::error::GitHub refused every read of worker-image.yaml's dispatched runs of $SHA (see gh's error above). This job cannot tell whether a build of $SHA already runs, so it dispatches none."
  exit 1
fi
found=${success_run:-$live_run}
if [ -n "$found" ]; then
  read -r run_id run_url <<<"$found"
  echo "reusing worker-image.yaml run $run_id, a dispatched build of $SHA: $run_url"
else
  if ! dispatched=$(gh_wait_reset gh api -X POST "repos/$GITHUB_REPOSITORY/actions/workflows/worker-image.yaml/dispatches" \
    -f ref="$REF" -F return_run_details=true --jq '"\(.workflow_run_id) \(.html_url)"'); then
    echo "::error::The dispatch call for worker-image.yaml on $REF failed (see gh's error above). This job cannot confirm the dispatch, so a build of $SHA may or may not run. It does not send the dispatch again."
    exit 1
  fi
  read -r run_id run_url <<<"$dispatched"
  if ! [[ $run_id =~ ^[0-9]+$ ]]; then
    echo "::error::GitHub's answer to the dispatch of worker-image.yaml on $REF names no run (workflow_run_id '$run_id'), so this job cannot tell which run builds $SHA. Find the run among worker-image.yaml's runs on $REF, or dispatch e2e.yaml again."
    exit 1
  fi
  echo "dispatched worker-image.yaml on $REF: run $run_id, $run_url"
  new_run_reads=$NEW_RUN_READS
fi
followed=("$run_id")
take_run

# The build job builds and probes the image, or keeps the image its tag already names, and the
# push job pushes the image the build job built, or skips when it kept one; the attest job gives
# the proof nothing it reads, so the wait ends at the push job's result.
# why: .github/ci-notes/ci-job-worker-image.md#why-a-kind-proof-dispatches-the-build-of-its-own-head-first
while :; do
  if ! read_run jobs "$new_run_reads" "the jobs of worker-image.yaml run $run_id ($url), which this job dispatched" \
    gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run_id/jobs?per_page=100" --jq "$JOBS_FILTER"; then
    echo "::error::GitHub refused every read of the jobs of worker-image.yaml run $run_id ($url) (see gh's error above). This job cannot tell whether the run pushed the image of $SHA, so the kind proof does not start."
    exit 1
  fi
  new_run_reads=1
  jobs_of "$jobs"
  unstarted=false
  if [ -n "$build" ]; then
    read -r status conclusion _ job_url <<<"$build"
    if [ "$status" = completed ]; then
      # GitHub cancels a commit's pending build when a newer run of the commit queues its own, so
      # another run of SHA may have taken this one's place, and GitHub's list can name it late.
      # why: .github/ci-notes/ci-job-worker-image.md#why-the-build-is-grouped-by-commit-and-never-cancelled
      if [ "$conclusion" = cancelled ]; then
        if [ "${#followed[@]}" -gt "$MOVES_MAX" ]; then
          printf -v names '%s, ' "${followed[@]}"
          echo "::error::The build jobs of worker-image.yaml runs ${names%, } of $SHA, which this job waited on in turn, each completed with conclusion cancelled, the last at $job_url. GitHub cancels a commit's pending build when a newer run of the commit queues its own, and one wave of kind proofs at a commit cancels at most $MOVES_MAX builds that one job waits on, so this job waits on no further run. The kind proof does not start. Dispatch e2e.yaml again."
          exit 1
        fi
        for ((reads = 1; ; reads++)); do
          if ! find_run "read $reads of $MOVE_READS after the cancellation"; then
            echo "::error::The build job of worker-image.yaml run $run_id of $SHA completed with conclusion cancelled: $job_url, and GitHub then refused every read of worker-image.yaml's dispatched runs of $SHA (see gh's error above), so this job cannot tell whether another run of $SHA took its place. The kind proof does not start."
            exit 1
          fi
          if [ -n "$success_run$live_run" ] || [ "$reads" -eq "$MOVE_READS" ]; then
            break
          fi
          echo "the list names no run of $SHA to wait on instead of run $run_id yet; reading it again in $WAIT_SECONDS s"
          sleep "$WAIT_SECONDS"
        done
        if [ -n "$success_run" ]; then
          take_success "whose build job completed with conclusion cancelled at $job_url"
        fi
        if [ -n "$live_run" ]; then
          read -r next_id next_url <<<"$live_run"
          echo "the build job of worker-image.yaml run $run_id of $SHA completed with conclusion cancelled: $job_url. GitHub cancels a commit's pending build when a newer run of the commit queues its own; waiting instead on worker-image.yaml run $next_id, the oldest dispatched build of $SHA listed that is queued or in progress (move ${#followed[@]} of $MOVES_MAX): $next_url"
          run_id=$next_id
          followed+=("$run_id")
          holder=''
          take_run
          continue
        fi
      fi
      if [ "$conclusion" != success ]; then
        echo "::error::The build job of worker-image.yaml run $run_id of $SHA completed with conclusion $conclusion, not success: $job_url. The kind proof does not start."
        exit 1
      fi
      if [ -n "$push" ]; then
        read -r push_status push_conclusion _ push_url <<<"$push"
        case "$push_status $push_conclusion" in
          "completed success")
            echo "worker-image.yaml run $run_id's build job built and probed the image of $SHA: $job_url, and its push job pushed it: $push_url"
            echo "the kind proof does not wait for the run's attest job, which gives it nothing it reads; the run: $url"
            exit 0
            ;;
          "completed skipped")
            echo "worker-image.yaml run $run_id's build job kept the image its tag already names, so its push job skipped: $job_url"
            echo "the kind proof does not wait for the run's attest job, which gives it nothing it reads; the run: $url"
            exit 0
            ;;
          "completed "*)
            echo "::error::The push job of worker-image.yaml run $run_id of $SHA completed with conclusion $push_conclusion, not success: $push_url. The kind proof does not start."
            exit 1
            ;;
        esac
        waiting="run $run_id's build job succeeded, and its push job is $push_status"
      else
        # GitHub lists a job once the jobs it needs have completed, so the push job can be missing
        # for a moment after the build job's success.
        if ! run=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run_id" \
          --jq '"\(.status) \(.conclusion)"'); then
          echo "::error::GitHub refused every read of worker-image.yaml run $run_id ($url) (see gh's error above), whose jobs list its build job's success and no push job yet. This job cannot tell whether the run has ended."
          exit 1
        fi
        read -r run_status run_conclusion <<<"$run"
        if [ "$run_status" = completed ]; then
          echo "::error::worker-image.yaml run $run_id ($url) of $SHA completed with conclusion $run_conclusion, and its jobs list its build job's success and no push job: the run ended with no result of its push job. The kind proof does not start."
          exit 1
        fi
        waiting="run $run_id's build job succeeded, and its jobs list no push job yet"
      fi
    else
      waiting="run $run_id's build job is $status"
      [ "$status" = in_progress ] || unstarted=true
    fi
  else
    if ! run=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run_id" \
      --jq '"\(.status) \(.conclusion)"'); then
      echo "::error::GitHub refused every read of worker-image.yaml run $run_id ($url) (see gh's error above), whose jobs list no build job yet. This job cannot tell whether the run has ended."
      exit 1
    fi
    read -r status conclusion <<<"$run"
    if [ "$status" = completed ]; then
      echo "::error::worker-image.yaml run $run_id ($url) of $SHA completed with conclusion $conclusion, and its jobs list no build job: the run ended with no result of its build job. The kind proof does not start."
      exit 1
    fi
    waiting="run $run_id is $status, and its jobs list no build job yet"
  fi
  # A build job that has not started can wait in its commit's group behind another run's build of
  # SHA past the step's limit, though that build succeeded, and that run completes only after its
  # attest job, so a success listed, or the holder's push job's success or skip, ends the wait. Jobs
  # that list no build job have none waiting there yet, so that round reads the run alone.
  # why: .github/ci-notes/ci-job-worker-image.md#why-a-kind-proof-dispatches-the-build-of-its-own-head-first
  if $unstarted; then
    if [ -n "$holder" ]; then
      read_holder
    else
      if ! find_run "while $waiting"; then
        echo "::error::GitHub refused every read of worker-image.yaml's dispatched runs of $SHA (see gh's error above) while $waiting, so this job cannot tell whether another run of $SHA pushed its image. The kind proof does not start."
        exit 1
      fi
      if [ -n "$success_run" ]; then
        take_success "whose build job has not started"
      fi
      holder=$live_run
      if [ -n "$holder" ]; then
        read -r holder_id holder_url <<<"$holder"
        echo "worker-image.yaml run $holder_id is the oldest dispatched build of $SHA listed that is queued or in progress and that this job has not waited on, while run $run_id's build job has not started; a push job of any run of $SHA that succeeded pushed its image, and a build job that kept its image left its push job skipped, so this job reads that run's jobs from the next round on: $holder_url"
      fi
    fi
  fi
  echo "$waiting; reading the run's jobs again in $WAIT_SECONDS s"
  sleep "$WAIT_SECONDS"
done
