#!/usr/bin/env bash
# The merge queue's cancel acts, and the proof of the removal act. Four programs share this file,
# each in a section of its own below that starts with its entry function's name, and the last
# lines pick one:
#   started_act      the cancel step of .github/workflows/ci.yaml's changes job, right after its
#                    checkout, on a merge_group run: force-cancels the groups of the same pull
#                    request the queue has replaced.
#   replacement_act  the same step on a replacement run, a workflow_dispatch whose inputs name
#                    replaces-run: force-cancels this run when its group's branch is gone or names
#                    another commit.
#   removal_act      .github/workflows/merge-group-removed.yaml, when the queue deletes a group's
#                    branch (REMOVED_REF set): force-cancels that group's unfinished run and its
#                    replacement runs. A person runs it with DRY_RUN=1 for a dry run, which makes
#                    no write.
#   report           `report <since>`, which a person runs: the proof of the removal act.
# On any other run the step runs no act: it says so and exits 0, so a schedule, a push of main and
# a dispatch that names no replaces-run make no call.
# The started and the removal acts hand their run lists to .github/scripts/merge-group-cancels.sh,
# which decides and prints one `cancel <run id>` line per run in the order to act on them, and
# every GitHub call goes through .github/scripts/gh-read.sh. merge-group-removed.yaml checks out
# with `sparse-checkout: .github` and the changes job checks out the whole tree, so this script
# and the ones it runs are in the checkout when the step runs. The runner sets $GITHUB_REPOSITORY,
# which every `gh` call names, and $GITHUB_SERVER_URL, for every step, and GITHUB_EVENT_NAME,
# GITHUB_EVENT_PATH, GITHUB_REF_NAME, GITHUB_RUN_ID and GITHUB_SHA, which pick the act and name
# the run it runs in.
# Its tests are in cancel-started-act.test.sh, which ci.yaml's test job runs.
#
# Run from the repository root, with $GITHUB_REPOSITORY set and the variables of the act:
#   .github/scripts/cancel-started-act.sh
# or, for the report, with an authenticated gh:
#   GITHUB_REPOSITORY=<owner>/<repo> .github/scripts/cancel-started-act.sh report <since>
set -euo pipefail
# shellcheck source=.github/scripts/gh-read.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/gh-read.sh"

# remote_url: the repository's git URL, which the removal act and the report read refs from.
remote_url() { echo "${GITHUB_SERVER_URL:-https://github.com}/$GITHUB_REPOSITORY.git"; }

# -------------------------------------------------------------------------------------------------
# started_act: the merge-group runs the queue has replaced, force-cancelled.
#
# It takes no argument. It reads GH_TOKEN, the run's own token, which the cancel step's own `env:`
# map sets for `gh`, and HEAD_BRANCH and RUN_ID, the asking run's queue branch and id, which
# merge-group-cancels.sh reads beside the RUNS this act exports. The step sets neither of those
# two, so the act takes each that is unset from the runner's GITHUB_REF_NAME or GITHUB_RUN_ID,
# which hold the same values, and exports it; a person or a test may still set them. The step's
# `# why:` line names the notes section that says what this act is for and the rules the step
# follows. The list goes through gh-read.sh's gh_read, its three-attempt ladder over
# gh_wait_reset, so one refusal GitHub lifts by itself is read again: merge-group run 45467602844
# (pull request #5331's second group) went red whole when the list answered HTTP 500 once, in job
# 138706588845. A list still refused after the three attempts fails the step, which
# `continue-on-error` keeps from failing changes. Each cancel goes through gh_wait_reset alone,
# which waits out a spent API budget within the step's limit (its STEP_TIMEOUT_MINUTES, 2 minutes)
# and fails by name past it. Once GitHub accepted a force-cancel the act writes `cancelled <run
# id>`, as the removal act does, so the newer run's log names each older run it ended; a cancel
# that fails leaves a warning and not a red step: the run it names may have completed between the
# list and the call.
started_act() {
  local acts act id
  HEAD_BRANCH=${HEAD_BRANCH-${GITHUB_REF_NAME:-}} RUN_ID=${RUN_ID-${GITHUB_RUN_ID:-}}
  export HEAD_BRANCH RUN_ID
  # The `--limit` is 100, well above the number of groups main's merge queue builds at once, and
  # this pull request's own groups are among those: gh's default of 20 runs could leave an older
  # group of it out of the list, and so out of the act.
  RUNS=$(gh_read gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yaml \
    --event merge_group --limit 100 --json databaseId,headBranch,status,createdAt)
  export RUNS
  acts=$(.github/scripts/merge-group-cancels.sh)
  while read -r act id; do
    [ "$act" = cancel ] || continue
    if gh_wait_reset gh api --silent --method POST \
      "repos/$GITHUB_REPOSITORY/actions/runs/$id/force-cancel" < /dev/null; then
      echo "cancelled $id"
    else
      echo "::warning::force-cancel of run $id failed; it may have completed already"
    fi
  done <<<"$acts"
}

# -------------------------------------------------------------------------------------------------
# replacement_act: this replacement run, force-cancelled when its group has left the queue.
#
# A replacement run is a workflow_dispatch of ci.yaml on a merge group's queue branch, at the
# group's head, that a verdict job of the group's run made to run one work of that run again (WK7,
# .github/scripts/ci-ok-replace.sh). GitHub can list a run some seconds after it accepted it, so a
# replacement dispatched just before the queue deleted the branch can be missing from every list
# the removal act reads; and a failed changes stops nothing, since typecheck and test run when
# changes did not succeed. So the cancel step runs this act in place of the started act on such a
# run. It reads GH_TOKEN and the runner's GITHUB_RUN_ID, GITHUB_REF_NAME and GITHUB_SHA, and makes
# two tests, in this order:
#   * which run this is, by the removal act's rule of merge-group-cancels.sh for a dispatch run:
#     its own run (actions/runs/$GITHUB_RUN_ID, a read by id) must have the actor
#     github-actions[bot] and a replacement title whose head is GITHUB_SHA, and the run that title
#     names must be a merge_group run of GITHUB_REF_NAME at GITHUB_SHA. Any other run, a person's
#     dispatch with a replacement's inputs among them, cancels nothing and says why;
#   * whether the group has left the queue: one `git ls-remote` of refs/heads/$GITHUB_REF_NAME,
#     as the removal act reads the refs. Gone, or at a commit other than GITHUB_SHA, the act writes
#     `cancel <run id>`, force-cancels its own run, its always() steps included, and writes
#     `cancelled <run id>` once GitHub accepted it; at GITHUB_SHA it says the queue still holds
#     the group and makes no other call. It needs neither the removal act's second read nor its
#     merged heads: a replacement runs this step at its start, before its verdict can let the
#     group merge, and a branch built again at the group's head names GITHUB_SHA.
# A fault cancels nothing, leaves a `::warning::` line and ends the act with 0, so the step
# never fails changes, which would fail the group (WK12c): a read GitHub still refuses after
# gh-read.sh's ladder, and a force-cancel GitHub refuses after the branch was read gone. A
# replacement this act did not end runs on until the removal act's lists or its group's verdict
# end it.

# replacement_title: the title ci.yaml's run-name gives a replacement run, with the replaced run's
# id, the work, the attempt and the head, which merge-group-cancels.sh parses alike.
replacement_title='^CI replacement: run ([0-9]+), work ([a-z0-9_-]+), attempt ([12]), head ([0-9a-f]{40})$'

# replaces_run: the replaces-run input of this run's event ($GITHUB_EVENT_PATH), or nothing.
replaces_run() { jq -r '.inputs["replaces-run"] // empty' "${GITHUB_EVENT_PATH:-/dev/null}" 2> /dev/null || true; }

# replacement_warn <the fault>: the warning that ends the replacement act with nothing cancelled.
replacement_warn() { echo "::warning::$1, so this run cancels nothing and runs on"; }

replacement_act() {
  local id=$GITHUB_RUN_ID ref=$GITHUB_REF_NAME sha=$GITHUB_SHA self actor title replaced named remote refs tip
  self=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$id") || {
    replacement_warn "GitHub refused the read of run $id at every attempt gh-read.sh made"
    return 0
  }
  actor=$(jq -r '.actor.login // ""' <<<"$self")
  title=$(jq -r '.display_title // ""' <<<"$self")
  if [ "$actor" != 'github-actions[bot]' ]; then
    echo "run $id was dispatched by ${actor:-no actor}, not github-actions[bot], which a verdict's dispatch runs as: it is no replacement run, so it cancels nothing"
    return 0
  fi
  if ! [[ $title =~ $replacement_title ]] || [ "${BASH_REMATCH[4]}" != "$sha" ]; then
    echo "run $id is titled '$title', which is no replacement title at this run's head $sha: it cancels nothing"
    return 0
  fi
  replaced=${BASH_REMATCH[1]}
  named=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$replaced") || {
    replacement_warn "GitHub refused the read of run $replaced, which run $id's title names, at every attempt gh-read.sh made"
    return 0
  }
  named=$(jq -r '"\(.event) run of \(.head_branch) at \(.head_sha)"' <<<"$named")
  if [ "$named" != "merge_group run of $ref at $sha" ]; then
    echo "run $id's title names run $replaced, a $named, and no merge_group run of $ref at $sha: it is no replacement of this group, so it cancels nothing"
    return 0
  fi
  remote=$(remote_url)
  refs=$(gh_read timeout --verbose 30 git ls-remote "$remote" "refs/heads/$ref") || {
    replacement_warn "the read of refs/heads/$ref from $remote failed at every attempt gh-read.sh made"
    return 0
  }
  tip=$(awk -v ref="refs/heads/$ref" '$2 == ref { print $1 }' <<<"$refs")
  if [ "$tip" = "$sha" ]; then
    echo "refs/heads/$ref names $sha, this run's head: the queue still holds the group, so run $id goes on"
    return 0
  fi
  echo "refs/heads/$ref is ${tip:+at }${tip:-gone}, not at this run's head $sha: the queue no longer holds the group, so run $id tests a tree that will not land: cancel it"
  echo "cancel $id"
  if gh_wait_reset gh api --silent --method POST "repos/$GITHUB_REPOSITORY/actions/runs/$id/force-cancel" < /dev/null; then
    echo "cancelled $id"
  else
    replacement_warn "GitHub refused the force-cancel of run $id"
  fi
}

# -------------------------------------------------------------------------------------------------
# removal_act: the unfinished runs of the group whose branch the queue deleted, force-cancelled.
#
# It reads GH_TOKEN, REMOVED_REF, the deleted branch with no refs/heads/, and DRY_RUN. It first
# asks merge-group-cancels.sh for REMOVED_REF's base branch, which refuses a name that is no queue
# branch before the act makes any call. It lists that branch's merge-group runs and its
# workflow_dispatch runs, among which are the group's replacement runs (replacement_act says what
# those are), whether or not a merge-group run of the branch is still going: a replacement can
# outlive the run it replaces, or GitHub may not have listed it yet. It reads the branch and its
# base (`git ls-remote` of $GITHUB_SERVER_URL/$GITHUB_REPOSITORY.git) twice, 10 seconds apart,
# lists the dispatch runs again after the second read, and joins the two dispatch lists by id.
# It counts an unfinished run merged when the base's tip at the
# second read contains its head (the compare API answers `identical` or `ahead`), and hands the
# merge-group runs, the joined dispatch runs, both reads and the merged heads to
# merge-group-cancels.sh's removal mode. After its cancels it lists the dispatch runs a third time,
# and judges and cancels by the same rule each run that only that list shows. Before each
# force-cancel it writes `cancel <run id>` on a line of its own, and after GitHub accepted it
# `cancelled <run id>`, which is how the report tells this act's cancels of merge-group runs from
# other ones; DRY_RUN=1 prints `would cancel <run id>` instead and makes no write. It stops on a
# read it could not make, with an `::error::` line that starts with `UNKNOWN:`: a list or a read
# GitHub still refuses after gh-read.sh's ladder (`UNKNOWN: read refused: <the read>`, after
# gh-read.sh's own line when the API budget is spent past the job's limit), or a read of the refs
# that listed no base branch. Such a stop cancels nothing, but in the pass of the third list, whose
# stop leaves the cancels before it standing. A force-cancel answered 409 warns (the run completed
# between the list and the call); any other refusal, a 403 for a missing scope above all, fails
# the job naming the run. .github/ci-notes/merge-group-removed.md says why this act runs on the
# `delete` event.

# read_refused <the read> [<what stands>]: ends the removal act red, for a list or a read GitHub
# still refused after gh-read.sh's ladder, saying that no run is cancelled, or what stands instead.
read_refused() {
  echo "::error::UNKNOWN: read refused: $1, at every attempt gh-read.sh made, ${2:-so no run of $REMOVED_REF is cancelled}" >&2
  exit 1
}

# dispatch_runs: ci.yaml's workflow_dispatch runs of REMOVED_REF, every page, as one JSON array in
# the shape merge-group-cancels.sh's DISPATCH_RUNS takes. A run GitHub gives with no title or no
# actor gets an empty one, which no rule reads as a replacement's.
dispatch_runs() {
  local listed
  listed=$(gh_read gh api --paginate \
    "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?event=workflow_dispatch&branch=$REMOVED_REF&per_page=100" \
    --jq '.workflow_runs[] | {id, head_branch, head_sha, status, created_at, display_title: (.display_title // ""), actor: {login: (.actor.login // "")}}') ||
    return 1
  jq -sc . <<<"$listed"
}

# unfinished_heads <merge-group runs> <dispatch runs>: the heads of the runs of either list that
# have not completed, one a line, each once.
unfinished_heads() {
  jq -rn --argjson runs "$1" --argjson dispatches "$2" \
    '[($runs[] | select(.status != "completed") | .headSha), ($dispatches[] | select(.status != "completed") | .head_sha)] | unique | .[]'
}

# removal_compare <what stands> <heads, one a line>: adds each head that the base's tip at the
# second read contains to merged, in removal_act's scope. A comparison GitHub refuses ends the act
# with read_refused, which says <what stands> when it is given.
removal_compare() {
  local head answer
  for head in $2; do
    answer=$(gh_read gh api "repos/$GITHUB_REPOSITORY/compare/$head...$tip" --jq .status) ||
      read_refused "the comparison of $head with $base's tip $tip" "$1"
    case $answer in
      identical | ahead) merged+=("$head") ;;
    esac
  done
}

# removal_cancel <decision> [<run id>...]: acts on each `cancel <run id>` line of the decision, of
# those run ids alone when any is given, as the header says; a refusal other than a 409 sets failed
# in removal_act's scope.
removal_cancel() {
  local acts=$1 act id refused words
  shift
  words=$(mktemp)
  while read -r act id; do
    [ "$act" = cancel ] || continue
    [ "$#" = 0 ] || [[ " $* " == *" $id "* ]] || continue
    if [ "${DRY_RUN:-}" = 1 ]; then
      echo "would cancel $id"
      continue
    fi
    # Logged before the call, so the log names every run the act tried to cancel; `cancelled
    # <id>`, after GitHub accepted it, is the line the report attributes this act's cancels by.
    echo "cancel $id"
    refused=0
    gh_wait_reset --stderr "$words" gh api --silent --method POST \
      "repos/$GITHUB_REPOSITORY/actions/runs/$id/force-cancel" < /dev/null || refused=$?
    cat "$words" >&2
    if [ "$refused" = 0 ]; then
      echo "cancelled $id"
      continue
    elif grep -q 'HTTP 409' "$words"; then
      echo "::warning::force-cancel of run $id was answered 409: the run completed between the list and the call"
    else
      echo "::error::force-cancel of run $id failed: $(head -n 1 "$words")" >&2
      failed=1
    fi
  done <<<"$acts"
  rm -f "$words"
}

removal_act() {
  local runs dispatches later fresh heads remote base first second tip acts status=0 failed='' stands
  local -a merged=() ids=()
  # merge-group-cancels.sh parses the branch name and the ref lines for the act and the decision
  # alike, and refuses a name that is no queue branch before any call.
  base=$(.github/scripts/merge-group-cancels.sh base)
  # The `--limit` is 20: one branch names one group, and the queue builds a group again under the
  # same name only after it removed the last one.
  runs=$(gh_read gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yaml --event merge_group \
    --branch "$REMOVED_REF" --limit 20 --json databaseId,headBranch,headSha,status,createdAt) ||
    read_refused "the list of ci.yaml merge-group runs of $REMOVED_REF"
  dispatches=$(dispatch_runs) || read_refused "the first list of ci.yaml workflow_dispatch runs of $REMOVED_REF"
  remote=$(remote_url)
  # `timeout --verbose` writes a line naming the timeout when a read hangs past 30 s, which is the
  # cause the report prints for a slow cancel; a plain `timeout` ends the read with no word at all.
  first=$(gh_read timeout --verbose 30 git ls-remote "$remote" "refs/heads/$REMOVED_REF" "refs/heads/$base") ||
    read_refused "the first read of refs/heads/$REMOVED_REF and refs/heads/$base from $remote"
  # Two reads, so a branch the queue deletes and makes again within seconds is not read as gone.
  sleep 10
  second=$(gh_read timeout --verbose 30 git ls-remote "$remote" "refs/heads/$REMOVED_REF" "refs/heads/$base") ||
    read_refused "the second read of refs/heads/$REMOVED_REF and refs/heads/$base from $remote"
  # The dispatch runs again, at least 10 seconds after their first list; a run's copy in this list
  # is the newer of its two.
  later=$(dispatch_runs) || read_refused "the second list of ci.yaml workflow_dispatch runs of $REMOVED_REF"
  dispatches=$(jq -nc --argjson first "$dispatches" --argjson later "$later" \
    'reduce ($first[], $later[]) as $run ({}; .[$run.id | tostring] = $run) | [.[]]')
  heads=$(unfinished_heads "$runs" "$dispatches")
  if [ -z "$heads" ]; then
    echo "no ci.yaml merge-group run of $REMOVED_REF is still going, nor any workflow_dispatch run in the first two lists; the third list will check for a run GitHub lists late"
  fi
  tip=$(READ_SECOND=$second .github/scripts/merge-group-cancels.sh tip)
  # With no base tip there is nothing to compare with: merge-group-cancels.sh says UNKNOWN for it.
  [ -z "$tip" ] || removal_compare '' "$heads"
  acts=$(RUNS=$runs DISPATCH_RUNS=$dispatches READ_FIRST=$first READ_SECOND=$second MERGED="${merged[*]}" \
    .github/scripts/merge-group-cancels.sh) || status=$?
  if [ "$status" = 3 ]; then
    echo "::error::UNKNOWN: a read of the refs listed no refs/heads/$base, so no run of $REMOVED_REF is cancelled" >&2
    exit 1
  elif [ "$status" != 0 ]; then
    exit "$status"
  fi
  removal_cancel "$acts"
  # The third list, after the cancels, for a replacement GitHub lists later than both lists above.
  stands="so no run that only the third list shows is cancelled, and the cancels above stand"
  later=$(dispatch_runs) || read_refused "the third list of ci.yaml workflow_dispatch runs of $REMOVED_REF" "$stands"
  fresh=$(jq -c --argjson seen "$dispatches" '[.[] | .id as $id | select(all($seen[]; .id != $id))]' <<<"$later")
  if [ "$fresh" = '[]' ]; then
    echo "the third list of the workflow_dispatch runs of $REMOVED_REF shows no run the first two did not"
  else
    mapfile -t ids < <(jq -r '.[].id' <<<"$fresh")
    echo "the third list of the workflow_dispatch runs of $REMOVED_REF shows run ${ids[*]}, which the first two did not: the decision below judges those by the same rule, and judges the merge-group runs again, whose cancels are made above"
    removal_compare "$stands" "$(jq -rn --argjson fresh "$fresh" --arg seen "$heads" \
      '($seen | split("\n")) as $seen | [$fresh[] | select(.status != "completed") | .head_sha] | unique | map(select(IN($seen[]) | not)) | .[]')"
    acts=$(RUNS=$runs DISPATCH_RUNS=$fresh READ_FIRST=$first READ_SECOND=$second MERGED="${merged[*]}" \
      .github/scripts/merge-group-cancels.sh)
    removal_cancel "$acts" "${ids[@]}"
  fi
  [ -z "$failed" ] || exit 1
}

# -------------------------------------------------------------------------------------------------
# report: the proof of the removal act, for a person.
#
# `report <since>` counts the merge-queue branches deleted since <since>, an RFC3339 UTC time, the
# canceller runs that acted on them, and each cancel's latency. CANCELLER_WORKFLOW names the
# canceller's workflow file (merge-group-removed.yaml when unset). Every `gh` call names the
# repository. Its reads:
#   read 2  ci.yaml's merge-group runs created since <since>, in --created windows of 12 hours
#           (GitHub returns at most 1,000 runs for a filtered list, so a window that returns 1,000
#           is UNKNOWN); a range includes both its ends, so runs are counted once, by databaseId;
#   read 1  the refs of $GITHUB_SERVER_URL/$GITHUB_REPOSITORY.git: refs/heads/main and every
#           gh-readonly-queue branch. It is made after read 2, so a group the queue built after
#           the run list was read is never counted as deleted; a read that lists no
#           refs/heads/main saw nothing and is UNKNOWN;
#   read 3  the canceller's runs, in the same windows and under the same rules, the last window
#           ending after read 1, so every branch read 1 no longer lists had its deletion's run
#           created inside it; each run is titled with the ref it was started for (its `run-name`).
#           A canceller run is created seconds after the deletion, so when a branch would be
#           missing, read 3 is made again at least 60 s after read 1, and the second answer counts;
#   read 4  for each cancelled ci.yaml run whose branch has a canceller run that concluded
#           `success`, and for each canceller run that concluded `failure` on a judged branch: its
#           job and the job's log. A finished job never changes, so the two answers are kept under
#           ${XDG_CACHE_HOME:-$HOME/.cache}/legion/cancel-report/, together once the log is in, and
#           read from there first; a fetch starts with the jobs read, whose answer carries the
#           budget's headers. Each read-4 call is made with `gh api -i`, and before each one the
#           newest X-RateLimit-Remaining, less the calls made since, must reach the smaller of
#           5,000 and half its X-RateLimit-Limit, or the report stops UNKNOWN: the installation's
#           budget is shared with every other session.
# A read GitHub still refuses after the ladder is UNKNOWN, naming the read and gh's words: a read
# 3 of a workflow that is not on the default branch is GitHub's 404, never a list of no runs.
#
# It prints `deleted <n>` (the queue branches of read 2's runs that read 1 does not list),
# `judged <j>` (those whose runs were last updated 600 s or more before read 3 began, and whose
# canceller runs all concluded or are 1,800 s old with no conclusion, or one concluded
# `success`), a `pending` line for each other branch whose runs are that old, naming each of its
# canceller runs with its conclusion, or its status and age (a canceller run can wait many
# minutes for a runner), `acted <m>` (the judged branches with a canceller run that concluded
# `success`), a `not acted` line for each judged branch whose canceller runs all concluded
# otherwise or reached 1,800 s with no conclusion, with each conclusion (or status and age) and,
# for a `failure`, what the job's log says: `stopped on a read` with its first
# `##[error]UNKNOWN:` line (the runner's form of the removal act's `::error::UNKNOWN:`), a stop
# the act is built for, or `a defect` with its first `##[error]` line. Then a `missing` line for
# each judged branch with no canceller run, `non-queue deletions: <s> skipped, <o> other` over
# the canceller runs created 600 s or more before read 3 (a job the canceller's `if:` skipped
# concludes within seconds), with each run of the other kind, one not concluded included (the
# `if:` must skip a branch that is no queue branch), and one row per cancel
# the act made, found by the act's `cancelled <run id>` line in the canceller's log: `<branch>
# run=<id> acquisition=<s> processing=<s> latency=<s>` (acquisition: job started minus canceller
# run created; processing: the cancelled run's updatedAt minus job started). A row whose
# processing is above 45 s also names its cause, the log's first `##[warning]` line (gh-read.sh's
# wait for a budget) or first line naming a timeout, or says NO CAUSE. Then `cancels <k>` and the
# median latency, the median processing and the maximum processing; with no cancel, `UNKNOWN: no
# removal since <since> cancelled a run`. Its exit, the first that applies: 3 when a read is
# refused, the budget is below its floor, read 1 lists no refs/heads/main, a window returns 1,000
# runs, read 2 is empty, or no deletion can be judged yet; 1 when deletions were judged, none has
# a canceller run and none is pending (the delete trigger starts no run); 2 when a judged branch
# is not acted or missing, a non-queue deletion's run did not conclude `skipped`, or a row says
# NO CAUSE; 0 otherwise.

# utc <epoch>: that second as an RFC3339 UTC time.
utc() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }

# report_unknown <why>: ends the report UNKNOWN, with exit 3.
report_unknown() {
  echo "UNKNOWN: $1"
  exit 3
}

# report_read <what it reads> <file> <command>...: the command through gh_read, its stdout in the
# file. A command GitHub still refused after the ladder ends the report UNKNOWN, naming the read
# and gh's last words.
report_read() {
  local what=$1 file=$2 words
  shift 2
  if gh_read "$@" > "$file" 2> "$report_dir/words"; then
    cat "$report_dir/words" >&2
    return 0
  fi
  cat "$report_dir/words" >&2
  words=$(grep -v '^[[:space:]]*$' "$report_dir/words" | tail -n 1) || true
  report_unknown "$what refused: ${words:-gh printed nothing}"
}

# report_keep <answer> <path>: keeps an answer gh returned with exit 0 in the store.
report_keep() {
  cp "$1" "$2.$$"
  mv "$2.$$" "$2"
}

# report_api <what it reads> <file> <gh api argument>...: one read-4 call, made with `gh api -i`,
# its body (the headers off) into the file. Before the call the budget must reach its floor, the
# smaller of 5,000 and half its X-RateLimit-Limit (the calls an hour the shared budget keeps for
# other sessions), read as the newest X-RateLimit-Remaining an answer carried less the calls made
# since: a log answer comes from GitHub's blob store and carries none. The report's first read-4
# call is made to take that reading, and an answer to it with none ends the report UNKNOWN.
report_api() {
  local what=$1 file=$2 header limit='' remaining='' reset='' floor left when
  shift 2
  if [ -n "$budget_remaining" ]; then
    floor=$((budget_limit / 2 < 5000 ? budget_limit / 2 : 5000))
    left=$((budget_remaining - budget_spent))
    if [ "$left" -lt "$floor" ]; then
      [[ $budget_reset =~ ^[0-9]+$ ]] && when=$(utc "$budget_reset") || when="its reset"
      report_unknown "GitHub API budget at $left of $budget_limit, below $floor; run the report again after $when"
    fi
  fi
  report_read "$what" "$report_dir/answer" gh api -i "$@"
  budget_spent=$((budget_spent + 1))
  {
    while IFS= read -r header; do
      header=${header%$'\r'}
      [ -n "$header" ] || break
      case ${header,,} in
        x-ratelimit-limit:*) limit=${header#*:} ;;
        x-ratelimit-remaining:*) remaining=${header#*:} ;;
        x-ratelimit-reset:*) reset=${header#*:} ;;
      esac
    done
    cat > "$file"
  } < "$report_dir/answer"
  limit=${limit// /} remaining=${remaining// /} reset=${reset// /}
  if [[ $remaining =~ ^[0-9]+$ && $limit =~ ^[0-9]+$ ]]; then
    budget_remaining=$remaining budget_limit=$limit budget_reset=$reset budget_spent=0
  elif [ -z "$budget_remaining" ]; then
    report_unknown "$what carried no X-RateLimit-Limit and X-RateLimit-Remaining, so the API budget is unread"
  fi
}

# report_canceller <canceller run id>: sets job_id and job_started from the run's first job, and
# log_file to that job's log, out of the store or from GitHub. The jobs answer is kept only once
# the log is in, so a fetch always starts with the jobs read. gh refuses to print a job log without
# --allow-escape-sequences: the runner writes each `run:` step's script line in colour. Returns 1,
# with the three empty, when the run holds no job.
report_canceller() {
  local stored=$report_store/run-$1.job
  job_id='' job_started='' log_file=''
  [ ! -e "$stored" ] || IFS=$'\t' read -r job_id job_started < "$stored" || true
  if [ -z "$job_id" ] || [ ! -e "$report_store/job-$job_id.log" ]; then
    report_api "read 4 (the job of $report_canceller run $1)" "$report_dir/job" \
      "repos/$GITHUB_REPOSITORY/actions/runs/$1/jobs" --jq "$report_job_jq"
    job_id='' job_started=''
    IFS=$'\t' read -r job_id job_started < "$report_dir/job" || true
    if ! [[ $job_id =~ ^[0-9]+$ && -n $job_started ]]; then
      job_id='' job_started=''
      return 1
    fi
    if [ ! -e "$report_store/job-$job_id.log" ]; then
      report_api "read 4 (the log of job $job_id of $report_canceller run $1)" "$report_dir/log" \
        --allow-escape-sequences "repos/$GITHUB_REPOSITORY/actions/jobs/$job_id/logs"
      report_keep "$report_dir/log" "$report_store/job-$job_id.log"
    fi
    report_keep "$report_dir/job" "$stored"
  fi
  log_file=$report_store/job-$job_id.log
}

# report_runs <read> <what it lists> <file> <gh run list argument>...: one run list of this
# repository in the report's windows, each refused as UNKNOWN when it returns GitHub's cap of 1,000
# results for a filtered list, the runs counted once by databaseId (a range includes both its
# ends), into the file.
report_runs() {
  local read=$1 what=$2 file=$3 window n=0
  shift 3
  echo '[]' > "$file.0"
  for window in "${windows[@]}"; do
    n=$((n + 1))
    report_read "$read ($what created $window)" "$file.$n" \
      gh run list --repo "$GITHUB_REPOSITORY" "$@" --created "$window" --limit 1000
    [ "$(jq length "$file.$n")" -lt 1000 ] ||
      report_unknown "$read returned 1,000 runs for $window, the most GitHub returns for a filtered run list, so it may hold only part of that window"
  done
  jq -n '[inputs[]] | unique_by(.databaseId)' "$file".* > "$file"
}

# first_line <pattern> <log>: the log's first line holding that fixed text, its timestamp off, its
# colour sequences (ESC [ … letter) removed whole and every other ESC character deleted, so no
# escape sequence reaches the terminal (gh hands the log over with them allowed).
first_line() {
  grep -m 1 -F -- "$1" "$2" |
    sed -E -e 's/^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z //' -e 's/\x1b\[[0-9;?]*[A-Za-z]//g' \
      -e 's/\x1b//g' || true
}

# median: the median of the numbers on stdin, one a line.
median() { jq -s 'sort | if length % 2 == 1 then .[length / 2 | floor] else (.[length / 2 - 1] + .[length / 2]) / 2 end'; }

read -r -d '' report_program <<'JQ' || true
def ts: sub("[.][0-9]+Z$"; "Z") | fromdateiso8601;
def queue: startswith("gh-readonly-queue/");
# A judged branch's canceller acted when one of its runs concluded success: a run whose only job
# was skipped concludes skipped, so a run alone proves nothing.
def acted: any(.runs[]; .conclusion == "success");
# A canceller run can wait many minutes for a runner; until it concludes, `gh run list` gives it
# the conclusion "". Younger than 1,800 s it leaves its branch pending; older, it counts as not
# acting, so a runner outage cannot read as a pass (cancellers here took 444 to 814 s from
# creation to completion on 2026-11-29).
def concluded: .status == "completed";

($listed | split("\n") | map(select(length > 0))) as $listed
| [$ci[0][] | select(.headBranch | queue)] as $runs
| $cancellers[0] as $cancellers
| ($runs | group_by(.headBranch) | map(select(.[0].headBranch | IN($listed[]) | not))) as $deleted
| [$deleted[]
   | .[0].headBranch as $branch
   | select(([.[] | .updatedAt | ts] | max) <= $read3 - 600)
   | {branch: $branch,
      runs: [$cancellers[] | select(.displayTitle == $branch)
             | ($read3 - (.createdAt | ts)) as $age
             | {id: .databaseId,
                conclusion: (if concluded then .conclusion
                             elif $age >= 1800 then "\(.status) for \($age) s"
                             else "not concluded" end),
                shown: (if concluded then .conclusion else "\(.status) for \($age) s" end)}]}]
  as $aged
| [$aged[] | select((acted | not) and any(.runs[]; .conclusion == "not concluded"))] as $pending
| [$aged[] | select(acted or all(.runs[]; .conclusion != "not concluded"))] as $judged
| {
    deleted: ($deleted | length),
    judged: ($judged | length),
    pending: $pending,
    acted: [$judged[] | select(acted) | .branch],
    not_acted: [$judged[] | select((.runs | length) > 0 and (acted | not))],
    missing: [$judged[] | select((.runs | length) == 0) | .branch],
    nonqueue: [$cancellers[] | select((.displayTitle | queue | not) and (.createdAt | ts) <= $read3 - 600)
               | {id: .databaseId, conclusion: (if concluded then .conclusion else "not concluded (\(.status))" end),
                  title: .displayTitle}],
    candidates: [$runs[] | select(.conclusion == "cancelled") | . as $run
                 | {branch: .headBranch, id: .databaseId, updated: (.updatedAt | ts),
                    cancellers: [$cancellers[]
                                 | select(.displayTitle == $run.headBranch and .conclusion == "success")
                                 | {id: .databaseId, created: (.createdAt | ts)}]}
                 | select((.cancellers | length) > 0)]
  }
JQ

# report_read3: read 3, its last window ending now, and the summary of reads 1 to 3. It sets read3
# and summary in report's scope.
report_read3() {
  read3=$(date -u +%s)
  windows[${#windows[@]} - 1]=${windows[-1]%..*}..$(utc "$read3")
  report_runs "read 3" "the $report_canceller runs" "$report_dir/cancellers.json" \
    --workflow "$report_canceller" --json databaseId,displayTitle,status,conclusion,createdAt
  summary=$(jq -n --slurpfile ci "$report_dir/ci.json" --slurpfile cancellers "$report_dir/cancellers.json" \
    --rawfile listed "$report_dir/listed" --argjson read3 "$read3" "$report_program")
}

report() {
  local since=${1:-} now start end remote summary judged lines line branch runs ids id \
    created started run_id updated row cause acquisition processing read1 read3 pause no_cause='' exit=0
  local -a windows=() latencies=() processings=()
  if ! [[ $since =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]]; then
    echo "usage: $0 report <since>, an RFC3339 UTC time such as 2026-11-29T08:00:00Z" >&2
    exit 64
  fi
  report_canceller=${CANCELLER_WORKFLOW:-merge-group-removed.yaml}
  report_store=${XDG_CACHE_HOME:-$HOME/.cache}/legion/cancel-report
  report_job_jq='.jobs[0] | [.id, .started_at] | @tsv'
  budget_remaining='' budget_limit='' budget_reset='' budget_spent=0
  mkdir -p "$report_store"
  report_dir=$(mktemp -d)
  trap 'rm -rf "$report_dir"' EXIT
  remote=$(remote_url)

  now=$(date -u +%s)
  start=$(date -u -d "$since" +%s)
  while [ "$start" -lt "$now" ]; do
    end=$((start + 43200 < now ? start + 43200 : now))
    windows+=("$(utc "$start")..$(utc "$end")")
    start=$end
  done

  report_runs "read 2" "the ci.yaml merge-group runs" "$report_dir/ci.json" \
    --workflow ci.yaml --event merge_group --json databaseId,headBranch,status,conclusion,createdAt,updatedAt
  [ "$(jq length "$report_dir/ci.json")" -gt 0 ] ||
    report_unknown "read 2 holds no ci.yaml merge-group run created since $since, so it names no branch to count"

  report_read "read 1 (the refs of $remote)" "$report_dir/refs" \
    timeout 30 git ls-remote "$remote" refs/heads/main 'refs/heads/gh-readonly-queue/*'
  read1=$(date -u +%s)
  grep -q $'\trefs/heads/main$' "$report_dir/refs" ||
    report_unknown "read 1 (the refs of $remote) listed no refs/heads/main, so it saw nothing, and every branch the queue holds would count as deleted"
  sed -n 's|^[0-9a-f]*\trefs/heads/||p' "$report_dir/refs" > "$report_dir/listed"

  # Read 3's last window ends now, after read 1, so a branch deleted between read 2 and read 1
  # has its canceller run inside it.
  report_read3
  # A branch deleted just before read 1 has its canceller run created seconds later (3 to 36 s
  # on 2026-11-29), maybe after read 3: read read 3 again before calling a branch missing.
  if [ "$(jq '.missing | length' <<<"$summary")" != 0 ]; then
    pause=$((read1 + 60 - $(date -u +%s)))
    [ "$pause" -le 0 ] || sleep "$pause"
    report_read3
  fi
  judged=$(jq .judged <<<"$summary")
  jq -r '"deleted \(.deleted)", "judged \(.judged)", (.pending[] | "pending \(.branch): \([.runs[] | "run \(.id) \(.shown)"] | join(", "))"),
    "acted \(.acted | length)"' <<<"$summary"
  [ "$judged" -gt 0 ] ||
    report_unknown "no queue branch deleted since $since can be judged yet: each one's runs were last updated less than 600 s before read 3, or a canceller run of it has not concluded, is younger than 1,800 s, and none of its runs acted"

  mapfile -t lines < <(jq -r '.not_acted[] | [.branch, ([.runs[] | "run \(.id) \(.conclusion)"] | join(", ")),
    ([.runs[] | select(.conclusion == "failure") | .id] | join(" "))] | @tsv' <<<"$summary")
  for line in "${lines[@]}"; do
    IFS=$'\t' read -r branch runs ids <<<"$line"
    echo "not acted $branch: $runs"
    for id in $ids; do
      if ! report_canceller "$id"; then
        echo "  run $id failure: its run holds no job"
        continue
      fi
      cause=$(first_line '##[error]UNKNOWN:' "$log_file")
      if [ -n "$cause" ]; then
        echo "  run $id failure, stopped on a read: $cause"
      else
        cause=$(first_line '##[error]' "$log_file")
        echo "  run $id failure, a defect: ${cause:-its job log holds no ##[error] line}"
      fi
    done
  done
  jq -r '.missing[] | "missing \(.)"' <<<"$summary"
  jq -r '.nonqueue | "non-queue deletions: \([.[] | select(.conclusion == "skipped")] | length) skipped, \([.[] | select(.conclusion != "skipped")] | length) other",
    (.[] | select(.conclusion != "skipped") | "  run \(.id) \(.conclusion): \(.title)")' <<<"$summary"

  mapfile -t lines < <(jq -r '.candidates[] | [.branch, .id, .updated, ([.cancellers[] | "\(.id):\(.created)"] | join(" "))] | @tsv' <<<"$summary")
  for line in "${lines[@]}"; do
    IFS=$'\t' read -r branch run_id updated runs <<<"$line"
    for id in $runs; do
      created=${id#*:} id=${id%%:*}
      report_canceller "$id" || report_unknown "read 4 (the job of $report_canceller run $id) answered no job for a run that concluded success"
      # No line anchor: each line of a stored log starts with its timestamp.
      grep -q -E "cancelled $run_id([^0-9]|\$)" "$log_file" || continue
      started=$(date -u -d "$job_started" +%s)
      acquisition=$((started - created)) processing=$((updated - started))
      row="$branch run=$run_id acquisition=$acquisition processing=$processing latency=$((acquisition + processing))"
      if [ "$processing" -gt 45 ]; then
        cause=$(first_line '##[warning]' "$log_file")
        [ -n "$cause" ] || cause=$(first_line timeout "$log_file")
        if [ -n "$cause" ]; then
          row+=" cause: $cause"
        else
          row+=" NO CAUSE"
          no_cause=1
        fi
      fi
      echo "$row"
      latencies+=($((acquisition + processing)))
      processings+=("$processing")
      break
    done
  done

  echo "cancels ${#latencies[@]}"
  if [ "${#latencies[@]}" -eq 0 ]; then
    echo "UNKNOWN: no removal since $since cancelled a run"
  else
    echo "median latency $(printf '%s\n' "${latencies[@]}" | median)"
    echo "median processing $(printf '%s\n' "${processings[@]}" | median)"
    echo "max processing $(printf '%s\n' "${processings[@]}" | jq -s max)"
  fi

  if [ "$(jq '(.missing | length) == .judged and (.pending | length) == 0' <<<"$summary")" = true ]; then
    echo "the delete trigger starts no run: $judged deletions were judged, and no $report_canceller run is titled with any of them"
    exit 1
  fi
  if [ "$(jq '(.not_acted | length) + (.missing | length) + ([.nonqueue[] | select(.conclusion != "skipped")] | length)' <<<"$summary")" != 0 ] ||
    [ -n "$no_cause" ]; then
    exit=2
  fi
  exit "$exit"
}

# -------------------------------------------------------------------------------------------------
# Which program runs: the report for `report <since>`; else the removal act when REMOVED_REF is
# set; else the replacement act on a workflow_dispatch whose inputs name replaces-run; else the
# started act on a merge_group run; else none, which says so and makes no call.
if [ "${1:-}" = report ]; then
  report "${2:-}"
elif [ -n "${REMOVED_REF:-}" ]; then
  removal_act
elif [ "${GITHUB_EVENT_NAME:-}" = workflow_dispatch ] && [ -n "$(replaces_run)" ]; then
  replacement_act
elif [ "${GITHUB_EVENT_NAME:-}" = merge_group ]; then
  started_act
else
  echo "this run's event is ${GITHUB_EVENT_NAME:-not set}: it is no merge_group run, and no workflow_dispatch whose inputs name replaces-run, so no act runs and nothing is cancelled"
fi
