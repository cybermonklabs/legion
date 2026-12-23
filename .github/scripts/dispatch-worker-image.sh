#!/usr/bin/env bash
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
NEW_RUN_WAIT_SECONDS=${NEW_RUN_WAIT_SECONDS:-10}
NEW_RUN_READS=4
new_run_reads=1
MOVES_MAX=3
MOVE_READS=7
followed=()
holder=''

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

find_run() {
  local pages runs id status conclusion html_url listed=''
  success_run='' live_run=''
  pages=$(gh_read gh api --paginate \
    "repos/$GITHUB_REPOSITORY/actions/workflows/worker-image.yaml/runs?event=workflow_dispatch&head_sha=$SHA&per_page=100") || return
  if ! runs=$(jq -sr -L "$script_dir" '
    include "workflow-run-pages";
    complete_workflow_runs
    | select((.display_title // "") | test("^Worker Image probe( · |$)") | not)
    | "\(.id) \(.status) \(.conclusion) \(.html_url)"' <<<"$pages"); then
    echo "::error::Cannot use worker-image.yaml's dispatched runs of $SHA: the workflow-run list is incomplete or invalid (see the completeness error above). This job dispatches no further build."
    exit 1
  fi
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

take_success() {
  local id html_url
  read -r id html_url <<<"$success_run"
  echo "worker-image.yaml run $id is a successful build of $SHA in another run: it completed with success, so its build job built, probed and pushed the image of $SHA, or kept the image its tag already names, and this job waits no more on run $run_id, $1: $html_url"
  exit 0
}

read_holder() {
  local id html_url build status conclusion job_id job_url
  read -r id html_url <<<"$holder"
  if ! build=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$id/jobs?per_page=100" \
    --jq 'first(.jobs[] | select(.name == "build") | "\(.status) \(.conclusion) \(.id) \(.html_url)")'); then
    echo "::error::GitHub refused every read of the jobs of worker-image.yaml run $id ($html_url) (see gh's error above), the oldest dispatched build of $SHA listed that is queued or in progress and that this job has not waited on, while $waiting, so this job cannot tell whether that run built the image of $SHA. The kind proof does not start."
    exit 1
  fi
  if [ -z "$build" ]; then
    echo "the jobs of worker-image.yaml run $id list no build job; this job reads the list of runs of $SHA again in the next round: $html_url"
    holder=''
    return
  fi
  read -r status conclusion job_id job_url <<<"$build"
  if [ "$status $conclusion" = "completed success" ]; then
    echo "worker-image.yaml run $id's build job $job_id built, probed and pushed the image of $SHA, or kept the image its tag already names: $job_url"
    echo "run $id is a run of $SHA whose build job succeeded, so this job waits no more on run $run_id, whose build job has not started, nor on run $id's attest job, which gives the proof nothing it reads; the run: $html_url"
    exit 0
  fi
  if [ "$status" = completed ]; then
    echo "the build job $job_id of worker-image.yaml run $id completed with conclusion $conclusion, not success: $job_url; this job reads the list of runs of $SHA again in the next round"
    holder=''
    return
  fi
  waiting="$waiting, and run $id's build job $job_id is $status: $job_url"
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

while :; do
  if ! read_run build "$new_run_reads" "the jobs of worker-image.yaml run $run_id ($url), which this job dispatched" \
    gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run_id/jobs?per_page=100" \
    --jq 'first(.jobs[] | select(.name == "build") | "\(.status) \(.conclusion) \(.html_url)")'; then
    echo "::error::GitHub refused every read of the jobs of worker-image.yaml run $run_id ($url) (see gh's error above). This job cannot tell whether the run's build job built the image of $SHA, so the kind proof does not start."
    exit 1
  fi
  new_run_reads=1
  if [ -n "$build" ]; then
    read -r status conclusion job_url <<<"$build"
    if [ "$status" = completed ]; then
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
      echo "worker-image.yaml run $run_id's build job built, probed and pushed the image of $SHA, or kept the image its tag already names: $job_url"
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
        echo "worker-image.yaml run $holder_id is the oldest dispatched build of $SHA listed that is queued or in progress and that this job has not waited on, while run $run_id's build job has not started; a build job of any run of $SHA that succeeded built or kept its image, so this job reads that run's jobs from the next round on: $holder_url"
      fi
    fi
  fi
  echo "$waiting; reading the run's jobs again in $WAIT_SECONDS s"
  sleep "$WAIT_SECONDS"
done
