#!/usr/bin/env bash
# Builds the worker image of an e2e.yaml run's head before a kind proof reads it, or waits on a
# build of that head already started: reads worker-image.yaml's dispatched runs of SHA, validates
# every page against total_count, and takes a run that published SHA's image, else waits on the
# oldest queued or in progress; when there is none, dispatches .github/workflows/worker-image.yaml
# on REF. Its build job builds, probes and pushes REF's head, or keeps the image its
# ghcr.io/cybermonklabs/legion-worker:sha-<12 hex> tag already names. It prints which run it took,
# the reused or the dispatched one, with its id and URL, reads that run once to hold it to SHA,
# then reads the run's jobs until its build job completes, and exits 0 when that job published
# the image, printing the job's URL and the run's.
# A run published SHA's image only where its build job completed with success and so did that
# job's "Record digest" step, which runs only where the run publishes (publish true, outside a
# merge group) and fails unless the build pushed a digest or the kept step read the one SHA's tag
# names. A run dispatched with publish false, or with nats_source_candidate, whose build job
# skips, built no image a proof can read, so its success counts for nothing here: it is passed
# over, including after this script began waiting on it, and selection starts again. This script
# dispatches at most once; a run it dispatched itself that fails to publish still fails the wait.
# The proof does not wait for the run's attest job, which gives it nothing it reads.
# A commit's builds share one group, so a build job that has not started can wait there behind
# another run's build of SHA past the step's limit, and that run completes only after its attest
# job. So once the run's jobs list a build job that has not started, it reads the list again, and
# a run there that published SHA's image ends the wait with exit 0, naming that run; else the list
# names the holder, the oldest run there queued or in progress that it has not waited on or passed
# over, and later rounds read the holder's jobs instead of the list, since a build job of SHA that
# published built or kept its image. The holder's build need not hold the group: a build job queued
# for a runner holds its commit's group, so while this job's own build waits for a runner, the
# holder's can wait behind it. The holder's build job's publishing success ends the wait with exit
# 0, whatever the holder's own status, naming the holder and that job; its end without success, or
# jobs that list no build job, send it back to the list, and its success without publishing passes
# the holder over too.
# GitHub cancels a commit's pending build when a newer run of the commit queues its own, so when
# the build job completes cancelled, it reads that list again, up to MOVE_READS reads WAIT_SECONDS
# apart, until one names a run it has not waited on that published SHA's image or is queued or in
# progress (a failed or cancelled run does not stop it), and ends the wait at such a published run,
# as above, or else waits instead on the oldest such run queued or in progress, naming both runs, up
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
#   * the run's build job completes with any conclusion but success or skipped, cancelled included
#     when MOVE_READS reads of the list after it hold no other run to wait on,
#   * a run this script dispatched completes with success without its Record digest step succeeding,
#     or its build job skips,
#   * no eligible run remains after a reused run published nothing and this script already dispatched,
#   * GitHub refuses every read of the jobs of a listed run that completed with success,
#   * GitHub refuses every read of that list read again after a cancelled build job, or while the
#     build job has not started, or every read of the holder's jobs,
#   * a later list of runs is incomplete, capped or otherwise invalid (it stops without retrying),
#   * the build jobs of MOVES_MAX + 1 runs it waited on each complete cancelled,
#   * or the run completes while its jobs list no build job, so with no result of that job.
#
# It sends the dispatch once, through gh-read.sh's gh_wait_reset, and reads the list of runs, the
# run and the run's jobs through gh_read, which ends a read at a 404. GitHub can answer 404 for a
# run it has just created, so the first read of a run it dispatched, and the first read of that
# run's jobs, each read again through a 404, up to four reads NEW_RUN_WAIT_SECONDS apart; any other
# 404, a reused run's or one it moved to included, ends the script. Each listed run that completed
# with success and that it has not passed over costs one more read, of its jobs, in the round that
# lists it. Each round of the wait that does not read the build job completed cancelled makes at
# most two calls besides those: the read of the run's jobs, then, while they list no build job, a
# read of the run, or, while they list a build job that has not started, a read of the list of runs
# while it knows no holder, else a read of the holder's jobs. A round that reads the build job
# completed cancelled makes the read of the run's jobs, then, after each of the first MOVES_MAX
# cancelled build jobs, 1 to MOVE_READS reads of that list, WAIT_SECONDS apart, and one read of the
# run it moves to when it moves; after one more cancelled build job it reads the list no more.
# Passing over a reused run whose build completed without publishing makes one list read, then
# reuses an eligible run or sends the script's one dispatch. The step's timeout-minutes bounds the wait.
#
# Run from anywhere: GH_TOKEN=... GITHUB_REPOSITORY=... REF=... SHA=...
#   .github/scripts/dispatch-worker-image.sh
# Its tests are in dispatch-worker-image.test.sh, which ci.yaml's test job runs.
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
# Only cancellations consume MOVES_MAX: passing over a manual proof does not cancel a build.
cancelled_runs=()
dispatched_run_id=''
# The runs of SHA whose build job it read completed without publishing SHA's image, which it takes
# no more as a success, a holder or a run to wait on.
passed_over=()
# published or unpublished: whether a build job's Record digest step completed with success.
readonly PUBLISHED='if any(.steps[]?; .name == "Record digest" and .conclusion == "success") then "published" else "unpublished" end'

# build_filter <fields>: the jq program that prints, of a run's jobs, the build job's status, its
# conclusion, PUBLISHED's answer and then <fields>, a jq string's text.
build_filter() {
  printf 'first(.jobs[] | select(.name == "build") | "\\(.status) \\(.conclusion) \\(%s) %s")' "$PUBLISHED" "$1"
}

# The holder: the oldest run of SHA the list names queued or in progress that the script has not
# waited on or passed over, taken while the build job of run run_id has not started, as
# "<id> <html_url>", or nothing while the script knows none. Its build need not hold the commit's
# group, which run run_id's own build holds while it waits for a runner; a build job of SHA that
# published built or kept its image.
holder=''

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
# conclusion, <note> naming the read. Of the runs this script has not waited on or passed over yet,
# sets success_run to the newest that completed with success and whose build job published SHA's
# image (published_run reads each such run's jobs, newest first, until one did), with
# success_job_url its build job's html_url, and live_run to the oldest queued or in progress, each
# as "<id> <html_url>" or nothing when there is none. An invalid list exits 1 without retrying;
# when GitHub refuses every read, returns gh_read's status.
# why: .github/ci-notes/ci-job-worker-image.md#why-a-kind-proof-dispatches-the-build-of-its-own-head-first
find_run() {
  local pages runs id status conclusion html_url listed='' candidate
  local -a successes=()
  success_run='' success_job_url='' live_run=''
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
    if [[ " ${followed[*]} ${passed_over[*]} " == *" $id "* ]]; then
      continue
    fi
    if [ "$status $conclusion" = "completed success" ]; then
      successes=("$id $html_url" "${successes[@]}")
    elif [ -z "$live_run" ] && { [ "$status" = queued ] || [ "$status" = in_progress ]; }; then
      live_run="$id $html_url"
    fi
  done <<<"$(tac <<<"$runs")"
  echo "worker-image.yaml's dispatched runs of $SHA${1:+ ($1)}, newest first: ${listed:-none}"
  for candidate in "${successes[@]}"; do
    # shellcheck disable=SC2086 # the id and the html_url, each one word
    if published_run $candidate; then
      success_run=$candidate
      return 0
    fi
  done
}

# published_run <id> <html_url>: reads once, through gh_read, the jobs of run <id>, a dispatched
# run of SHA listed completed with success. Returns 0, with success_job_url set to the build job's
# html_url, where that job published SHA's image; else prints why, adds the run to passed_over and
# returns 1. Prints one ::error:: line and exits 1 when GitHub refuses every read.
published_run() {
  local id=$1 html_url=$2 build status conclusion published job_url
  if ! build=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$id/jobs?per_page=100" \
    --jq "$(build_filter '\(.html_url)')"); then
    echo "::error::GitHub refused every read of the jobs of worker-image.yaml run $id ($html_url) (see gh's error above), a dispatched run of $SHA that completed with success, so this job cannot tell whether that run published the image of $SHA. The kind proof does not start."
    exit 1
  fi
  read -r status conclusion published job_url <<<"$build"
  if [ "$status $conclusion $published" = "completed success published" ]; then
    success_job_url=$job_url
    return 0
  fi
  echo "worker-image.yaml run $id of $SHA completed with success, but its build job, ${build:-not listed}, published no image of $SHA: a run dispatched with publish false, or with nats_source_candidate, records no digest, so this job passes it over: $html_url"
  passed_over+=("$id")
  return 1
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
# script has not waited on, whose build job published SHA's image, built or kept, and exits 0.
take_success() {
  local id html_url
  read -r id html_url <<<"$success_run"
  echo "worker-image.yaml run $id is a successful build of $SHA in another run: its build job built, probed and pushed the image of $SHA, or kept the image its tag already names, and recorded its digest, so this job waits no more on run $run_id, $1: $success_job_url; the run: $html_url"
  exit 0
}

# read_holder: reads the jobs of run holder once, through gh_read. A build job of that run that
# published built or kept SHA's image, whatever the run's own status, so it then prints that run
# and job and exits 0; one that completed otherwise, or jobs that list none, forget the holder, so
# the next round reads the list again, and one that succeeded without publishing also passes it
# over; one not completed is added to waiting.
read_holder() {
  local id html_url build status conclusion published job_id job_url
  read -r id html_url <<<"$holder"
  if ! build=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$id/jobs?per_page=100" \
    --jq "$(build_filter '\(.id) \(.html_url)')"); then
    echo "::error::GitHub refused every read of the jobs of worker-image.yaml run $id ($html_url) (see gh's error above), the oldest dispatched build of $SHA listed that is queued or in progress and that this job has not waited on, while $waiting, so this job cannot tell whether that run built the image of $SHA. The kind proof does not start."
    exit 1
  fi
  if [ -z "$build" ]; then
    echo "the jobs of worker-image.yaml run $id list no build job; this job reads the list of runs of $SHA again in the next round: $html_url"
    holder=''
    return
  fi
  read -r status conclusion published job_id job_url <<<"$build"
  if [ "$status $conclusion $published" = "completed success published" ]; then
    echo "worker-image.yaml run $id's build job $job_id built, probed and pushed the image of $SHA, or kept the image its tag already names, and recorded its digest: $job_url"
    echo "run $id is a run of $SHA whose build job succeeded, so this job waits no more on run $run_id, whose build job has not started, nor on run $id's attest job, which gives the proof nothing it reads; the run: $html_url"
    exit 0
  fi
  if [ "$status" = completed ] && { [ "$conclusion" = success ] || [ "$conclusion" = skipped ]; }; then
    echo "the build job $job_id of worker-image.yaml run $id completed with conclusion $conclusion and recorded no digest, so the run, dispatched with publish false or with nats_source_candidate, published no image of $SHA: $job_url; this job passes it over and reads the list of runs of $SHA again in the next round"
    passed_over+=("$id")
    holder=''
    return
  fi
  if [ "$status" = completed ]; then
    echo "the build job $job_id of worker-image.yaml run $id completed with conclusion $conclusion, not success: $job_url; this job reads the list of runs of $SHA again in the next round"
    holder=''
    return
  fi
  waiting="$waiting, and run $id's build job $job_id is $status: $job_url"
}

# take_selected_run: takes find_run's published success or live run, or dispatches once when none
# remains. Every selected run's head is read before it can satisfy the wait.
take_selected_run() {
  new_run_reads=1
  if [ -n "$success_run" ]; then
    read -r run_id run_url <<<"$success_run"
    echo "reusing worker-image.yaml run $run_id, a dispatched build of $SHA that published its image: $run_url"
    followed+=("$run_id")
    take_run
    echo "worker-image.yaml run $run_id's build job built, probed and pushed the image of $SHA, or kept the image its tag already names, and recorded its digest: $success_job_url"
    echo "the kind proof does not wait for the run's attest job, which gives it nothing it reads; the run: $url"
    exit 0
  fi
  if [ -n "$live_run" ]; then
    read -r run_id run_url <<<"$live_run"
    echo "reusing worker-image.yaml run $run_id, a dispatched build of $SHA: $run_url"
  else
    if [ -n "$dispatched_run_id" ]; then
      echo "::error::No eligible publishing run of $SHA remains after passing over a nonpublishing run. This job already dispatched worker-image.yaml run $dispatched_run_id and sends no further dispatch. The kind proof does not start."
      exit 1
    fi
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
    dispatched_run_id=$run_id
    echo "dispatched worker-image.yaml on $REF: run $run_id, $run_url"
    new_run_reads=$NEW_RUN_READS
  fi
  followed+=("$run_id")
  holder=''
  take_run
}

if ! find_run; then
  echo "::error::GitHub refused every read of worker-image.yaml's dispatched runs of $SHA (see gh's error above). This job cannot tell whether a build of $SHA already runs, so it dispatches none."
  exit 1
fi
take_selected_run

# The build job builds, probes and pushes the image or keeps the image its tag already names;
# the attest job gives the proof nothing it reads, so the wait ends at the build job's result.
# why: .github/ci-notes/ci-job-worker-image.md#why-a-kind-proof-dispatches-the-build-of-its-own-head-first
while :; do
  if ! read_run build "$new_run_reads" "the jobs of worker-image.yaml run $run_id ($url), which this job dispatched" \
    gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run_id/jobs?per_page=100" \
    --jq "$(build_filter '\(.html_url)')"; then
    echo "::error::GitHub refused every read of the jobs of worker-image.yaml run $run_id ($url) (see gh's error above). This job cannot tell whether the run's build job built the image of $SHA, so the kind proof does not start."
    exit 1
  fi
  new_run_reads=1
  if [ -n "$build" ]; then
    read -r status conclusion published job_url <<<"$build"
    if [ "$status" = completed ]; then
      if [ "$run_id" != "$dispatched_run_id" ] && \
        { [ "$conclusion" = skipped ] || { [ "$conclusion" = success ] && [ "$published" != published ]; }; }; then
        echo "worker-image.yaml run $run_id of $SHA was reused, but its build job completed with conclusion $conclusion without publishing: $job_url; this job passes it over and selects a publishing run again"
        passed_over+=("$run_id")
        if ! find_run "after the reused run $run_id published nothing"; then
          echo "::error::GitHub refused every read of worker-image.yaml's dispatched runs of $SHA (see gh's error above) after a reused run published nothing, so this job cannot select a publishing run. The kind proof does not start."
          exit 1
        fi
        take_selected_run
        continue
      fi
      # GitHub cancels a commit's pending build when a newer run of the commit queues its own, so
      # another run of SHA may have taken this one's place, and GitHub's list can name it late.
      # why: .github/ci-notes/ci-job-worker-image.md#why-the-build-is-grouped-by-commit-and-never-cancelled
      if [ "$conclusion" = cancelled ]; then
        cancelled_runs+=("$run_id")
        if [ "${#cancelled_runs[@]}" -gt "$MOVES_MAX" ]; then
          printf -v names '%s, ' "${cancelled_runs[@]}"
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
          echo "the build job of worker-image.yaml run $run_id of $SHA completed with conclusion cancelled: $job_url. GitHub cancels a commit's pending build when a newer run of the commit queues its own; waiting instead on worker-image.yaml run $next_id, the oldest dispatched build of $SHA listed that is queued or in progress (move ${#cancelled_runs[@]} of $MOVES_MAX): $next_url"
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
      if [ "$published" != published ]; then
        echo "::error::The build job of worker-image.yaml run $run_id of $SHA completed with success, but its Record digest step did not: this job dispatched that publishing run, so the missing publication is a failure: $job_url. The kind proof does not start."
        exit 1
      fi
      echo "worker-image.yaml run $run_id's build job built, probed and pushed the image of $SHA, or kept the image its tag already names, and recorded its digest: $job_url"
      echo "the kind proof does not wait for the run's attest job, which gives it nothing it reads; the run: $url"
      exit 0
    fi
    waiting="run $run_id's build job is $status"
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
  # SHA past the step's limit, though that build published, and that run completes only after its
  # attest job, so a published run listed, or the holder's build job publishing, ends the wait.
  # Jobs that list no build job have none waiting there yet, so that round reads the run alone.
  # why: .github/ci-notes/ci-job-worker-image.md#why-a-kind-proof-dispatches-the-build-of-its-own-head-first
  if [ -n "$build" ] && [ "$status" != in_progress ]; then
    if [ -n "$holder" ]; then
      read_holder
    else
      if ! find_run "while $waiting"; then
        echo "::error::GitHub refused every read of worker-image.yaml's dispatched runs of $SHA (see gh's error above) while $waiting, so this job cannot tell whether another run of $SHA built its image. The kind proof does not start."
        exit 1
      fi
      if [ -n "$success_run" ]; then
        take_success "whose build job has not started"
      fi
      holder=$live_run
      if [ -n "$holder" ]; then
        read -r holder_id holder_url <<<"$holder"
        echo "worker-image.yaml run $holder_id is the oldest dispatched build of $SHA listed that is queued or in progress and that this job has not waited on, while run $run_id's build job has not started; a build job of any run of $SHA that published built or kept its image, so this job reads that run's jobs from the next round on: $holder_url"
      fi
    fi
  fi
  echo "$waiting; reading the run's jobs again in $WAIT_SECONDS s"
  sleep "$WAIT_SECONDS"
done
