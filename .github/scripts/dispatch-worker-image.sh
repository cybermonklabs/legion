#!/usr/bin/env bash
# Builds the worker image of an e2e.yaml run's head before a kind proof reads it, or waits on a
# build of that head already started: reads worker-image.yaml's dispatched runs of SHA, every
# page, and waits on the first one that is queued, in progress or completed with success; when
# there is none, dispatches .github/workflows/worker-image.yaml on REF, which builds REF's head,
# probes it and pushes its ghcr.io/cybermonklabs/legion-worker:sha-<12 hex> tag. It prints which
# run it took, the reused or the dispatched one, with its id and URL, reads that run once to hold it
# to SHA, then reads the run's jobs until its build job completes, and exits 0 only when that job
# succeeded, printing the job's URL and the run's: that job builds the image, probes it and pushes
# its tag, and the proof does not wait for the run's attest job, which gives it nothing it reads.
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
#   WAIT_SECONDS       optional: seconds between two reads of the run's jobs, 30 by default (the
#                      tests set 0).
#   JOB_TIMEOUT_MINUTES, STEP_TIMEOUT_MINUTES  the head-worker-image job's and this step's
#                      timeout-minutes, from the job's env and the step's, the limits
#                      gh-read.sh's wait for the dispatch and for each read stays within.
#
# It prints one ::error:: line of its own, on stderr, and exits 1 when:
#   * every read of worker-image.yaml's runs of SHA is refused (it then dispatches nothing),
#   * the dispatch call fails,
#   * GitHub's answer to the dispatch names no run (no workflow_run_id),
#   * the run builds a commit other than SHA, at its first read,
#   * every read of the run is refused,
#   * every read of the run's jobs is refused,
#   * the run's build job completes with any conclusion but success,
#   * or the run completes while its jobs list no build job, so with no result of that job.
# A read refused at every attempt has the ladder's own ::error:: of exhaustion above that line,
# and a read GitHub gave an answer no retry changes ends at that attempt, with the ladder's
# ::error:: naming the answer, except the read of a run this step has just dispatched (below).
#
# It sends the dispatch once, through gh-read.sh's gh_wait_reset, and never through a ladder. It
# reads the list of runs, the run and the run's jobs through .github/scripts/ci-retry.sh's
# retry_fetch, the one retry every API call of this repository's CI makes: five attempts, each
# bounded at 30 s, the last starting 150 s
# after the first. Each runs that ladder through gh_wait_reset as well, which waits out a spent
# API budget only when the wait and one more ladder fit within the step's limit and the job's,
# and fails by name otherwise. Every workflow command this script prints goes to stderr, where it
# stays in order with the ladders' stop-commands blocks (ci-retry.sh's header says why). Each
# wait makes one call, the read of the jobs, and one more, a read of the run, only while the jobs
# list no build job. The step's timeout-minutes bounds the wait.
#
# Run from anywhere: GH_TOKEN=... GITHUB_REPOSITORY=... REF=... SHA=...
#   .github/scripts/dispatch-worker-image.sh
# Its tests are in dispatch-worker-image.test.sh, which ci.yaml's test job runs.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-retry.sh
. "$script_dir/ci-retry.sh"
# shellcheck source=.github/scripts/gh-read.sh
. "$script_dir/gh-read.sh"

for input in GH_TOKEN GITHUB_REPOSITORY REF SHA; do
  if [ -z "${!input:-}" ]; then
    echo "::error::dispatch-worker-image.sh needs $input in its environment" >&2
    exit 1
  fi
done
WAIT_SECONDS=${WAIT_SECONDS:-30}

# why: .github/ci-notes/ci-job-worker-image.md#why-a-kind-proof-dispatches-the-build-of-its-own-head-first
# Every read here goes through retry_fetch at 30 s an attempt, the bound .github/ci-budgets.md's
# Retries note gives a `gh api` read, run through gh-read.sh's gh_wait_reset. The ladder prints
# the successful attempt's output alone, so no refused attempt's body reaches the capture.
if ! runs=$(gh_wait_reset retry_fetch "worker-image.yaml's dispatched runs of $SHA" 30 -- gh api --paginate \
  "repos/$GITHUB_REPOSITORY/actions/workflows/worker-image.yaml/runs?event=workflow_dispatch&head_sha=$SHA&per_page=100" \
  --jq '.workflow_runs[] | select(.status == "queued" or .status == "in_progress" or (.status == "completed" and .conclusion == "success")) | "\(.id) \(.html_url)"'); then
  echo "::error::GitHub refused every read of worker-image.yaml's dispatched runs of $SHA (see gh's error above). This job cannot tell whether a build of $SHA already runs, so it dispatches none." >&2
  exit 1
fi
# after_dispatch: the words in front of gh in the read of the run once this step has dispatched
# that run itself (the read says why); none for a listed run.
after_dispatch=()
if [ -n "$runs" ]; then
  read -r run_id run_url <<<"$runs"
  echo "reusing worker-image.yaml run $run_id, a dispatched build of $SHA: $run_url"
else
  if ! dispatched=$(gh_wait_reset gh api -X POST "repos/$GITHUB_REPOSITORY/actions/workflows/worker-image.yaml/dispatches" \
    -f ref="$REF" -F return_run_details=true --jq '"\(.workflow_run_id) \(.html_url)"'); then
    echo "::error::The dispatch call for worker-image.yaml on $REF failed (see gh's error above). This job cannot confirm the dispatch, so a build of $SHA may or may not run. It does not send the dispatch again." >&2
    exit 1
  fi
  read -r run_id run_url <<<"$dispatched"
  if ! [[ $run_id =~ ^[0-9]+$ ]]; then
    echo "::error::GitHub's answer to the dispatch of worker-image.yaml on $REF names no run (workflow_run_id '$run_id'), so this job cannot tell which run builds $SHA. Find the run among worker-image.yaml's runs on $REF, or dispatch e2e.yaml again." >&2
    exit 1
  fi
  echo "dispatched worker-image.yaml on $REF: run $run_id, $run_url"
  after_dispatch=(env CI_RETRY_PERMANENT_ANSWER=)
fi

# A 404 to the read just after this step's own dispatch is GitHub not yet showing the run the
# dispatch's answer named, which a later read finds: so after a dispatch every attempt of this
# ladder runs. `env CI_RETRY_PERMANENT_ANSWER=` runs gh with that variable empty, so gh-read.sh's
# gh leaves retry_fetch no word (_gh_read_permanent): a 404 or a 410 takes all five attempts, and
# so do a 401 and a 403 that names no rate limit, since that one word is all the helper's stop
# reads. No line gh writes for any of them matches retry_fetch's default pattern. gh_wait_reset
# still reads each answer's status and headers off gh's request trace, so it still waits out a
# rate limit. A listed run, which GitHub already shows, keeps the stop at an answer no retry
# changes, as every other read here does.
if ! run=$(gh_wait_reset retry_fetch "worker-image.yaml run $run_id" 30 -- \
  "${after_dispatch[@]}" gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run_id" --jq '"\(.head_sha) \(.html_url)"'); then
  echo "::error::GitHub refused every read of worker-image.yaml run $run_id (see gh's error above). This job cannot tell whether the run built $SHA." >&2
  exit 1
fi
read -r head url <<<"$run"
if [ "$head" != "$SHA" ]; then
  echo "::error::worker-image.yaml run $run_id ($url) builds $head, not $SHA, which this e2e run checks out. $REF moved after this e2e run started. Dispatch e2e.yaml again at the new head of $REF." >&2
  exit 1
fi

# The build job builds the image, probes it and pushes its tag; the attest job gives the proof
# nothing it reads, so the wait ends at the build job's result.
# why: .github/ci-notes/ci-job-worker-image.md#why-a-kind-proof-dispatches-the-build-of-its-own-head-first
while :; do
  if ! build=$(gh_wait_reset retry_fetch "the jobs of worker-image.yaml run $run_id" 30 -- \
    gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run_id/jobs?per_page=100" \
    --jq 'first(.jobs[] | select(.name == "build") | "\(.status) \(.conclusion) \(.html_url)")'); then
    echo "::error::GitHub refused every read of the jobs of worker-image.yaml run $run_id ($url) (see gh's error above). This job cannot tell whether the run's build job built the image of $SHA, so the kind proof does not start." >&2
    exit 1
  fi
  if [ -n "$build" ]; then
    read -r status conclusion job_url <<<"$build"
    if [ "$status" = completed ]; then
      if [ "$conclusion" != success ]; then
        echo "::error::The build job of worker-image.yaml run $run_id of $SHA completed with conclusion $conclusion, not success: $job_url. The kind proof does not start." >&2
        exit 1
      fi
      echo "worker-image.yaml run $run_id's build job built, probed and pushed the image of $SHA: $job_url"
      echo "the kind proof does not wait for the run's attest job, which gives it nothing it reads; the run: $url"
      exit 0
    fi
    echo "run $run_id's build job is $status; reading the run's jobs again in $WAIT_SECONDS s"
  else
    if ! run=$(gh_wait_reset retry_fetch "worker-image.yaml run $run_id" 30 -- \
      gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run_id" --jq '"\(.status) \(.conclusion)"'); then
      echo "::error::GitHub refused every read of worker-image.yaml run $run_id ($url) (see gh's error above), whose jobs list no build job yet. This job cannot tell whether the run has ended." >&2
      exit 1
    fi
    read -r status conclusion <<<"$run"
    if [ "$status" = completed ]; then
      echo "::error::worker-image.yaml run $run_id ($url) of $SHA completed with conclusion $conclusion, and its jobs list no build job: the run ended with no result of its build job. The kind proof does not start." >&2
      exit 1
    fi
    echo "run $run_id is $status, and its jobs list no build job yet; reading them again in $WAIT_SECONDS s"
  fi
  sleep "$WAIT_SECONDS"
done
