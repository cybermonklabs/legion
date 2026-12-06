#!/usr/bin/env bash
# Builds the worker image of an e2e.yaml run's head before a kind proof reads it, or waits on a
# build of that head already started: reads worker-image.yaml's dispatched runs of SHA, every
# page, and waits on the first one that is queued, in progress or completed with success; when
# there is none, dispatches .github/workflows/worker-image.yaml on REF, which builds REF's head,
# probes it and pushes its ghcr.io/cybermonklabs/legion-worker:sha-<12 hex> tag. It prints which
# run it took, the reused or the dispatched one, with its id and URL, reads that run until it
# completes, and exits 0 only when the run built SHA and succeeded, printing the run's URL.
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
#   WAIT_SECONDS       optional: seconds between two reads of the run, 30 by default (the tests
#                      set 0).
#   GH_RETRY_SECONDS   optional: gh-read.sh's pause before a refused read is made again.
#
# It prints one ::error:: line and exits 1 when:
#   * every read of worker-image.yaml's runs of SHA is refused (it then dispatches nothing),
#   * the dispatch call fails,
#   * GitHub's answer to the dispatch names no run (no workflow_run_id),
#   * the run builds a commit other than SHA, at its first read,
#   * every read of the run is refused,
#   * or the run completes with any conclusion but success.
#
# It sends the dispatch once, through gh-read.sh's gh_wait_reset, and reads the list of runs and
# the run through gh_read. The step's timeout-minutes bounds the wait.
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

# why: .github/ci-notes/ci-job-worker-image.md#why-a-kind-proof-dispatches-the-build-of-its-own-head-first
if ! runs=$(gh_read gh api --paginate \
  "repos/$GITHUB_REPOSITORY/actions/workflows/worker-image.yaml/runs?event=workflow_dispatch&head_sha=$SHA&per_page=100" \
  --jq '.workflow_runs[] | select(.status == "queued" or .status == "in_progress" or (.status == "completed" and .conclusion == "success")) | "\(.id) \(.html_url)"'); then
  echo "::error::GitHub refused every read of worker-image.yaml's dispatched runs of $SHA (see gh's error above). This job cannot tell whether a build of $SHA already runs, so it dispatches none."
  exit 1
fi
if [ -n "$runs" ]; then
  read -r run_id run_url <<<"$runs"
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
fi

while :; do
  if ! run=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run_id" \
    --jq '"\(.head_sha) \(.status) \(.conclusion) \(.html_url)"'); then
    echo "::error::GitHub refused every read of worker-image.yaml run $run_id (see gh's error above). This job cannot tell whether the run built $SHA."
    exit 1
  fi
  read -r head status conclusion url <<<"$run"
  if [ "$head" != "$SHA" ]; then
    echo "::error::worker-image.yaml run $run_id ($url) builds $head, not $SHA, which this e2e run checks out. $REF moved after this e2e run started. Dispatch e2e.yaml again at the new head of $REF."
    exit 1
  fi
  [ "$status" != completed ] || break
  echo "run $run_id is $status; reading it again in $WAIT_SECONDS s"
  sleep "$WAIT_SECONDS"
done

if [ "$conclusion" != success ]; then
  echo "::error::worker-image.yaml run $run_id ($url) of $SHA completed with conclusion $conclusion, not success. The kind proof does not start."
  exit 1
fi
echo "worker-image.yaml run $run_id built, probed and pushed the image of $SHA: $url"
