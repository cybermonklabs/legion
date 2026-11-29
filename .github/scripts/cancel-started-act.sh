#!/usr/bin/env bash
# The merge-group runs the queue no longer needs, force-cancelled, in one of two acts. Each reads
# the run list of ci.yaml's merge_group runs, hands it to .github/scripts/merge-group-cancels.sh,
# which decides and prints one `cancel <run id>` line per run in the order to act on them, and
# makes one force-cancel call per line.
#
# Who runs it:
#   * the second of the two steps of .github/workflows/ci.yaml's cancel-started job, after its
#     checkout: the started act, over the groups the queue has replaced. The job's `# why:` line
#     names the notes section that says what that act is for and the rules the job follows;
#   * the one step of .github/workflows/merge-group-removed.yaml after its checkout, with
#     REMOVED_REF set: the removal act, over the runs of the group whose branch the queue deleted.
#     .github/ci-notes/merge-group-removed.md says why it runs on the `delete` event;
#   * a person, for a dry run of the removal act (DRY_RUN=1, which makes no write).
# Both workflows check out with `sparse-checkout: .github`, so this script and the ones it runs
# are in the checkout when the step runs.
#
# The started act takes no argument and reads three variables its step's own `env:` map sets:
# GH_TOKEN, the run's own token, for `gh`; and HEAD_BRANCH and RUN_ID, this run's queue branch and
# id, which merge-group-cancels.sh reads beside the RUNS this script exports. A cancel that fails
# leaves a warning and not a red job: the run it names may have completed between the list and the
# call.
#
# The removal act reads GH_TOKEN and REMOVED_REF, the deleted branch with no refs/heads/, and
# DRY_RUN. It lists that branch's merge-group runs; with none unfinished it says so and makes no
# other call. Otherwise it reads the branch and its base (`git ls-remote` of
# $GITHUB_SERVER_URL/$GITHUB_REPOSITORY.git) twice, 10 seconds apart, counts an unfinished run
# merged when the base's tip at the second read contains its head (the compare API answers
# `identical` or `ahead`), and hands the list, both reads and the merged heads to
# merge-group-cancels.sh's removal mode. Before each force-cancel it writes `cancel <run id>` on a
# line of its own, which is how `.github/scripts/cancel-started-act.sh report` tells this act's
# cancels from other ones; DRY_RUN=1 prints `would cancel <run id>` instead and makes no write. A
# list or a read GitHub still refuses after the ladder ends the job red with
# `::error::UNKNOWN: read refused: <the read>` and cancels nothing, and so does a read that lists
# no base branch. A force-cancel answered 409 warns (the run completed between the list and the
# call); any other refusal, a 403 for a missing scope above all, fails the job naming the run.
#
# The runner sets $GITHUB_REPOSITORY, which every `gh` call names, and $GITHUB_SERVER_URL, for
# every step. The list and each read go through gh-read.sh's gh_read, its three-attempt ladder over
# gh_wait_reset, so one refusal GitHub lifts by itself is read again rather than failing the merge
# group: merge-group run 45467602844 (pull request #5331's second group) went red whole when the
# list answered HTTP 500 once, in job 138706588845. Each cancel goes through gh_wait_reset alone,
# which waits out a spent API budget within the step's JOB_TIMEOUT_MINUTES and fails by name past
# it. Its tests are in cancel-started-act.test.sh, which ci.yaml's test job runs.
#
# Run from the repository root, with $GITHUB_REPOSITORY set and the variables of the act:
#   .github/scripts/cancel-started-act.sh
set -euo pipefail
# shellcheck source=.github/scripts/gh-read.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/gh-read.sh"

# read_refused <the read>: ends the removal act red with nothing cancelled, for a list or a read
# GitHub still refused after gh-read.sh's ladder.
read_refused() {
  echo "::error::UNKNOWN: read refused: $1, at every attempt gh-read.sh made, so no run of $REMOVED_REF is cancelled" >&2
  exit 1
}

# base_tip <read> <base>: the commit a `git ls-remote` read names for refs/heads/<base>, or nothing.
base_tip() {
  local sha ref
  while IFS=$'\t' read -r sha ref; do
    [ "$ref" != "refs/heads/$2" ] || echo "$sha"
  done <<<"$1"
}

removal_act() {
  local runs heads remote base first second tip head answer acts act id words status=0 failed=''
  local -a merged=()
  # The `--limit` is 20: one branch names one group, and the queue builds a group again under the
  # same name only after it removed the last one.
  runs=$(gh_read gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yaml --event merge_group \
    --branch "$REMOVED_REF" --limit 20 --json databaseId,headBranch,headSha,status,createdAt) ||
    read_refused "the list of ci.yaml merge-group runs of $REMOVED_REF"
  heads=$(jq -r '[.[] | select(.status != "completed") | .headSha] | unique | .[]' <<<"$runs")
  if [ -z "$heads" ]; then
    echo "no ci.yaml merge-group run of $REMOVED_REF is still going, so nothing is cancelled"
    return
  fi
  remote=${GITHUB_SERVER_URL:-https://github.com}/$GITHUB_REPOSITORY.git
  base=${REMOVED_REF#gh-readonly-queue/}
  base=${base%/pr-*}
  first=$(gh_read timeout 30 git ls-remote "$remote" "refs/heads/$REMOVED_REF" "refs/heads/$base") ||
    read_refused "the first read of refs/heads/$REMOVED_REF and refs/heads/$base from $remote"
  # Two reads, so a branch the queue deletes and makes again within seconds is not read as gone.
  sleep 10
  second=$(gh_read timeout 30 git ls-remote "$remote" "refs/heads/$REMOVED_REF" "refs/heads/$base") ||
    read_refused "the second read of refs/heads/$REMOVED_REF and refs/heads/$base from $remote"
  tip=$(base_tip "$second" "$base")
  # With no base tip there is nothing to compare with: merge-group-cancels.sh says UNKNOWN for it.
  if [ -n "$tip" ]; then
    for head in $heads; do
      answer=$(gh_read gh api "repos/$GITHUB_REPOSITORY/compare/$head...$tip" --jq .status) ||
        read_refused "the comparison of $head with $base's tip $tip"
      case $answer in
        identical | ahead) merged+=("$head") ;;
      esac
    done
  fi
  acts=$(RUNS=$runs READ_FIRST=$first READ_SECOND=$second MERGED="${merged[*]}" \
    .github/scripts/merge-group-cancels.sh) || status=$?
  if [ "$status" = 3 ]; then
    echo "::error::UNKNOWN: a read of the refs listed no refs/heads/$base, so no run of $REMOVED_REF is cancelled" >&2
    exit 1
  elif [ "$status" != 0 ]; then
    exit "$status"
  fi
  words=$(mktemp)
  while read -r act id; do
    [ "$act" = cancel ] || continue
    if [ "${DRY_RUN:-}" = 1 ]; then
      echo "would cancel $id"
      continue
    fi
    # The line the report attributes this cancel by, written before the call.
    echo "cancel $id"
    if gh_wait_reset --stderr "$words" gh api --silent --method POST \
      "repos/$GITHUB_REPOSITORY/actions/runs/$id/force-cancel" < /dev/null; then
      cat "$words" >&2
    elif grep -q 'HTTP 409' "$words"; then
      cat "$words" >&2
      echo "::warning::force-cancel of run $id was answered 409: the run completed between the list and the call"
    else
      cat "$words" >&2
      echo "::error::force-cancel of run $id failed: $(head -n 1 "$words")" >&2
      failed=1
    fi
  done <<<"$acts"
  rm -f "$words"
  [ -z "$failed" ] || exit 1
}

if [ -n "${REMOVED_REF:-}" ]; then
  removal_act
  exit 0
fi

# The `--limit` is 100, well above the number of groups main's merge queue builds at once, and
# this pull request's own groups are among those: gh's default of 20 runs could leave an older
# group of it out of the list, and so out of the act.
RUNS=$(gh_read gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yaml \
  --event merge_group --limit 100 --json databaseId,headBranch,status,createdAt)
export RUNS
acts=$(.github/scripts/merge-group-cancels.sh)
while read -r act id; do
  [ "$act" = cancel ] || continue
  gh_wait_reset gh api --silent --method POST \
    "repos/$GITHUB_REPOSITORY/actions/runs/$id/force-cancel" ||
    echo "::warning::force-cancel of run $id failed; it may have completed already"
done <<<"$acts"
