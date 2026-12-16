#!/usr/bin/env bash
# The runs of a pull request's older heads, force-cancelled: ci.yaml's targets step "Cancel the
# runs of this pull request's older heads", at the start of each pull-request run's targets job.
# ci.yaml keys a pull-request run's concurrency group on the pull request and its head
# (`ci-pr-<number>-<head sha>`), so a run of a new head waits for no run of an older head; this act
# ends those runs instead. It is non-gating (continue-on-error: true); read that step's log for
# its decisions.
# why: .github/ci-notes/ci-job-targets.md#concurrency-and-check-names
#
# It takes no argument and reads, from its step's `env:` map: GH_TOKEN, the run's own token, for
# `gh`; PR_NUMBER, the pull request's number; HEAD_SHA, the head this run tests; HEAD_REF and
# HEAD_REPOSITORY, the pull request's head branch and the repository it is in, as the event names
# them; and RUN_ID, this run's id. The runner sets GITHUB_REPOSITORY. It makes two reads through
# gh-read.sh's gh_read, with up to three attempts for a transient failure, in this order:
#   1. the newest 100 of ci.yaml's pull_request runs of HEAD_REF (`GET
#      repos/<repo>/actions/workflows/ci.yaml/runs`, event=pull_request, branch=HEAD_REF);
#   2. the pull request (`GET repos/<repo>/pulls/<number>`): its state, current head, head branch
#      and head repository.
# It force-cancels each run of the list that has not completed, whose head repository and head
# branch are the pull request's, and whose head SHA is neither the pull request's current head nor
# HEAD_SHA. It reads no run's `pull_requests` field, which GitHub leaves empty on many runs, and
# no run id decides anything: a late run of an older head can carry the higher id.
#
# Two heads are spared, and each for a reason of its own. A run of the current head is the run
# whose checks the merge waits for: cancelled while it waits for a runner, it writes no check at
# all. And this run can test a head a newer push has already replaced: HEAD_SHA is spared so that
# a run never cancels itself. The pull request is read after the list so that its current head is
# never older than a run the list holds: every run listed was created by a push GitHub had taken
# before the read, so a head pushed between the two reads is the current head, never a stranger.
# A pull request that is not open cancels nothing: tests-closed.yaml ends its run, and a re-run of
# a closed one would read a head that a later pull request of the same branch has moved past.
#
# It prints one line for the pull request (`pull request #<n>: head <sha> of <repository>:<branch>;
# this run, <run id>, tests <sha>`), then, for each unfinished run of the list, `keep <run id>
# <head sha>: <why>` or, before its force-cancel, `cancel <run id> <head sha>`, and `cancelled
# <run id>` once GitHub accepted it. A force-cancel answered 409 warns (the run completed between
# the list and the call); any other refusal is an `::error::` naming the run, after which it
# still acts on the rest and then exits 1. It stops, cancelling nothing, with an `::error::` line
# that starts with `UNKNOWN:` on an input that is not a number, a full SHA or a name, a read GitHub
# still refuses after gh-read.sh's ladder, or a pull request that names no head SHA, or a head
# branch or repository other than the event's (a deleted or renamed fork). A list that does not
# hold this run cannot have seen every run it is to judge, so it warns `UNKNOWN:` and acts on the
# runs it holds, each of which the rule above judges alone.
# Its harness is the graph target //.github/scripts:cancel_older_heads_test.
#
# Run from the repository root, with $GITHUB_REPOSITORY and the variables above set:
#   .github/scripts/cancel-older-heads.sh
set -euo pipefail
# shellcheck source=.github/scripts/gh-read.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/gh-read.sh"

# unknown <why>: ends the act red, before any cancel.
unknown() {
  echo "::error::UNKNOWN: $1, so no run is cancelled" >&2
  exit 1
}

[[ ${PR_NUMBER:-} =~ ^[1-9][0-9]*$ ]] || unknown "PR_NUMBER '${PR_NUMBER:-}' is no pull request number"
[[ ${HEAD_SHA:-} =~ ^[0-9a-f]{40}$ ]] || unknown "HEAD_SHA '${HEAD_SHA:-}' is no full commit SHA"
[[ ${RUN_ID:-} =~ ^[1-9][0-9]*$ ]] || unknown "RUN_ID '${RUN_ID:-}' is no run id"
[ -n "${HEAD_REF:-}" ] || unknown "HEAD_REF names no branch"
[[ ${HEAD_REPOSITORY:-} =~ ^[^/]+/[^/]+$ ]] || unknown "HEAD_REPOSITORY '${HEAD_REPOSITORY:-}' is no owner/name"
branch=$HEAD_REF
repository=$HEAD_REPOSITORY

# list_runs: ci.yaml's pull_request runs of the branch, into `runs`.
list_runs() {
  runs=$(gh_read gh api --method GET "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs" \
    -f event=pull_request -f branch="$branch" -f exclude_pull_requests=true -f per_page=100 \
    --jq '[.workflow_runs[] | {id, head_sha, head_branch, status, repository: (.head_repository.full_name // "")}]') ||
    unknown "read refused: ci.yaml's pull_request runs of $branch, at every attempt gh-read.sh made"
}

# read_pull: the pull request's state and current head, into `state` and `current`, once it names
# the event's head branch and repository.
read_pull() {
  local pull head_ref head_repository
  # One line of four fields split at the unit separator, which no field holds and which, unlike a
  # tab, `read` does not run together when a field is empty.
  pull=$(gh_read gh api "repos/$GITHUB_REPOSITORY/pulls/$PR_NUMBER" \
    --jq '[.state // "", .head.sha // "", .head.ref // "", .head.repo.full_name // ""] | join("\u001f")') ||
    unknown "read refused: pull request #$PR_NUMBER, at every attempt gh-read.sh made"
  IFS=$'\x1f' read -r state current head_ref head_repository <<<"$pull"
  [[ $current =~ ^[0-9a-f]{40}$ ]] || unknown "pull request #$PR_NUMBER names no head SHA ('$current')"
  [ "$head_ref" = "$branch" ] && [ "${head_repository,,}" = "${repository,,}" ] ||
    unknown "pull request #$PR_NUMBER names the head ${head_repository:-(no repository)}:$head_ref, where the event names $repository:$branch"
}

list_runs
read_pull
echo "pull request #$PR_NUMBER: head $current of $repository:$branch; this run, $RUN_ID, tests $HEAD_SHA"
if [ "$state" != open ]; then
  echo "pull request #$PR_NUMBER is $state, so no run is cancelled"
  exit 0
fi

# One line for each unfinished run: keep, with why, or cancel. GitHub compares a repository's name
# whatever its case, and a branch's and a SHA's as written.
decisions=$(jq -r --arg current "$current" --arg own "$HEAD_SHA" --arg branch "$branch" \
  --arg repository "$repository" '.[] | select(.status != "completed")
  | if (.repository | ascii_downcase) != ($repository | ascii_downcase) or .head_branch != $branch then
      "keep \(.id) \(.head_sha): its head is \(.repository):\(.head_branch), not that of the pull request"
    elif .head_sha == $current then
      "keep \(.id) \(.head_sha): the current head of the pull request"
    elif .head_sha == $own then
      "keep \(.id) \(.head_sha): the head of this run"
    else
      "cancel \(.id) \(.head_sha)"
    end' <<<"$runs") || unknown "the list of ci.yaml's pull_request runs of $branch is no list of runs"

if [ "$(jq --argjson own "$RUN_ID" 'any(.[]; .id == $own)' <<<"$runs")" != true ]; then
  echo "::warning::UNKNOWN: the list of ci.yaml's pull_request runs of $branch does not hold this run, $RUN_ID, so it may not hold every run of an older head; the runs it holds are judged alone"
fi

words=$(mktemp)
trap 'rm -f "$words"' EXIT
failed=''
while read -r act id head; do
  [ -n "${act:-}" ] || continue
  if [ "$act" != cancel ]; then
    echo "$act $id $head"
    continue
  fi
  echo "cancel $id $head"
  refused=0
  gh_wait_reset --stderr "$words" gh api --silent --method POST \
    "repos/$GITHUB_REPOSITORY/actions/runs/$id/force-cancel" < /dev/null || refused=$?
  cat "$words" >&2
  if [ "$refused" = 0 ]; then
    echo "cancelled $id"
  elif grep -q 'HTTP 409' "$words"; then
    echo "::warning::force-cancel of run $id was answered 409: the run completed between the list and the call"
  else
    echo "::error::force-cancel of run $id failed: $(head -n 1 "$words")" >&2
    failed=1
  fi
done <<<"$decisions"
[ -z "$failed" ] || exit 1
