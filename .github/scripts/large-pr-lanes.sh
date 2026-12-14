#!/usr/bin/env bash
# The three halves of the approval-time run of a large pull request
# (.github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head).
#
# A pull request's run holds the slow suites back (they run in the merge queue), so a defect only
# a slow suite finds first fails in the queue, which removes the entry and rebuilds every group
# behind it. A large pull request is where that costs most, so its slow suites run once more
# before the queue: at the head a reviewer approves. That run is
# .github/workflows/large-pr-lanes.yaml, which calls ci.yaml on the approval's pull_request_review
# event; on that event every `changes` output a pull request holds back takes Bazel's selection
# verdict, as on a merge group.
#
#   label  large-pr-label.yaml's job on a pull request: reads the pull request's size and puts the
#          label large-pr on a large pull request, or takes it off one that is no longer large.
#          Large is LARGE_FILES (100) changed files or more, or LARGE_LINES (10,000) additions
#          plus deletions or more. The approval workflow reads the label rather than the size,
#          because a review's event carries no size (its payload holds a simple pull request: no
#          additions, deletions or changed_files) and the workflow's jobs must be decided from the
#          event alone, before any runner starts: see `hold`. The size and the labels are read
#          from the pull_request event's payload (GITHUB_EVENT_PATH), and from the pull request
#          itself only where the payload leaves a size out. large-pr-label.yaml's job `if:`
#          compares those same payload fields, a missing one as 0, so a payload that leaves every
#          size out reaches that read only for a pull request that already carries the label. A
#          fork's pull request is passed over: its token cannot write a label, and its change
#          reaches the queue only once a maintainer takes the branch into this repository, where it
#          is labelled at the next push.
#
#   lead   the `lead` job of large-pr-lanes.yaml: decides whether this approval runs the suites
#          (`run=true` in GITHUB_OUTPUT) or follows the approval-time run already at this head
#          (`run=false`, the run it follows named in its log). It follows the earliest earlier run
#          of that workflow at HEAD_SHA whose ci-ok job is still open or passed (to_follow). So
#          two approval-time runs never test one head at once, unless transient reads exhaust
#          their ladder: ci.yaml's concurrency group on this event is the merge commit.
#          The CI image builds key on image and commit, and GitHub keeps one pending run per
#          group, cancelling it when a third arrives. Exhausted transient reads run the suites
#          with a warning. A known permanent refusal fails without a decision or another read.
#          An incomplete, capped or otherwise invalid run list, or a sort failure, leaves no
#          lead decision. A completed unsuccessful current lead makes hold fail with that
#          job's conclusion and URL. A genuine follower after a successful lead propagates
#          structural and sort refusals without retrying that list. A transport refusal
#          instead keeps its readable-list wait.
#
#   hold   large-pr-lanes.yaml's job named ci-ok. It has no needs, so GitHub creates its check run,
#          queued, the moment it creates the run, and that pending ci-ok holds the pull request out
#          of the queue: a required check that exists and is pending makes GitHub refuse the
#          enqueue.
#          A failed lead of this attempt fails the hold before any caller or follower decision.
#          While lead is pending, older caller work and skips cannot decide this attempt.
#          A successful lead admits caller work or a skip at its attempt or later; an older
#          successful lead therefore preserves a hold-only rerun's decision. With no lead,
#          only current-attempt called work proves the dependency's successful run decision.
#          Then:
#          * when this run's CALLER runs (a job `<CALLER> / …` is listed), it waits for
#            `<CALLER> / ci-ok`, ci.yaml's own verdict, which GitHub creates only once every job
#            it needs has ended, and concludes as it did: success exits 0, anything else exits 1.
#            A verdict of this attempt that is listed and not completed (queued, waiting for a
#            runner, or running) is waited for, to this job's timeout-minutes. A run whose other
#            CALLER jobs all ended and that lists no verdict of this attempt
#            (LARGE_PR_HOLD_ENDED_READS reads in a row) fails;
#          * when CALLER is skipped (`lead` chose to follow), it chooses again by to_follow, waits
#            for that run's ci-ok and concludes as it did. When no run is open or passed any more,
#            it fails;
#          * when the rules above admit neither caller nor follower, it uses this invocation's
#            metadata-wait clock. The first readable unresolved jobs response starts it.
#            A pending lead clears it. A refused read neither starts nor clears it.
#            One clock can span a missing lead, an older unsuccessful lead, and a successful
#            lead whose eligible caller work or skip is not listed. On a readable unresolved
#            response once that clock reaches LARGE_PR_HOLD_START_SECONDS, the hold fails.
#            With no lead, it names the missing decision. With an older unsuccessful lead,
#            it names that attempt, conclusion and URL. With a successful lead but no eligible
#            caller metadata, it reports cancellation or concurrency waiting as possible causes.
#            A completed unsuccessful lead of this attempt fails immediately, naming its
#            conclusion and URL, without waiting for this limit.
#            The default limit is 300 seconds. It is not measured from an older lead's end
#            or from the beginning of the job's checkout.
#          Failures and lead's transient-read warning print remedy's oldest-first rerun order.
#          Ordinarily remedy reads failed approval-time runs for diagnostic rerun commands.
#          A permanent refusal uses `remedy -`, which makes no request.
#          Rerun each only after it ends: GitHub refuses a rerun of a run still running.
#          A follower does not adopt its source's next verdict automatically.
#          Missing-input and usage errors name the missing input or accepted mode.
#
# Its inputs, from the step's env:
#   label: GH_TOKEN, and GITHUB_EVENT_PATH and GITHUB_REPOSITORY as Actions sets them.
#   lead:  GH_TOKEN, HEAD_SHA (the pull request's head), and GITHUB_REPOSITORY, GITHUB_RUN_ID and
#          GITHUB_OUTPUT as Actions sets them.
#   hold:  GH_TOKEN, HEAD_SHA, GITHUB_REPOSITORY, GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT (as Actions
#          sets them), CALLER (the id of large-pr-lanes.yaml's job that calls ci.yaml),
#          LARGE_PR_HOLD_POLL_SECONDS (optional, 60 by default; the tests set 0),
#          LARGE_PR_HOLD_ENDED_READS (optional, 3 by default) and LARGE_PR_HOLD_START_SECONDS
#          (optional, 300 by default).
#   GH_RETRY_SECONDS   optional: gh-read.sh's knob, the tests' way to retry without waiting.
#
# Run from anywhere: large-pr-lanes.sh label|lead|hold. Its tests are in large-pr-lanes.test.sh,
# which ci.yaml's test job runs.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

LABEL='large-pr'
LARGE_FILES=100
LARGE_LINES=10000
WORKFLOW_PATH='.github/workflows/large-pr-lanes.yaml'
# The hold settings configure the polling interval, the ended-without-verdict read limit,
# and the metadata-wait limit. The header defines when that clock starts and clears.
# The lead transport warning quotes the metadata-wait limit.
HOLD_POLL=${LARGE_PR_HOLD_POLL_SECONDS:-60}
HOLD_ENDED_READS=${LARGE_PR_HOLD_ENDED_READS:-3}
HOLD_START_LIMIT=${LARGE_PR_HOLD_START_SECONDS:-300}

need() {
  local input
  for input in "$@"; do
    if [ -z "${!input:-}" ]; then
      echo "::error::large-pr-lanes.sh $mode needs $input in its environment"
      exit 1
    fi
  done
}

label() {
  need GH_TOKEN GITHUB_EVENT_PATH GITHUB_REPOSITORY
  local fields number head_repo additions deletions changed has
  if ! fields=$(jq -er --arg label "$LABEL" '.pull_request
      | if type == "object" and (.number | type) == "number" then . else error("no pull request") end
      | [.number, (.head.repo.full_name // "-"), (.additions // "-"), (.deletions // "-"),
         (.changed_files // "-"), ([.labels[]?.name | ascii_downcase] | index($label) != null)]
      | @tsv' "$GITHUB_EVENT_PATH" 2>/dev/null); then
    echo "::error::large-pr-lanes.sh label reads a pull_request event, and $GITHUB_EVENT_PATH carries no pull request"
    exit 1
  fi
  IFS=$'\t' read -r number head_repo additions deletions changed has <<<"$fields"
  if [ "$head_repo" != "$GITHUB_REPOSITORY" ]; then
    echo "#$number comes from $head_repo, a fork, whose token cannot write a label: passed over; it is labelled at its first push once a maintainer takes the branch into $GITHUB_REPOSITORY"
    return 0
  fi
  if [ "$additions" = - ] || [ "$deletions" = - ] || [ "$changed" = - ]; then
    if ! fields=$(gh_read gh api "repos/$GITHUB_REPOSITORY/pulls/$number" \
      --jq '[.additions, .deletions, .changed_files] | @tsv'); then
      echo "::error::the event left out the size of #$number and GitHub refused the pull request at every attempt gh-read.sh made, so this step cannot tell whether an approval of it must run the slow suites"
      exit 1
    fi
    IFS=$'\t' read -r additions deletions changed <<<"$fields"
  fi
  local value
  for value in "$additions" "$deletions" "$changed"; do
    if ! [[ $value =~ ^[0-9]+$ ]]; then
      echo "::error::the size of #$number reads '$additions' additions, '$deletions' deletions and '$changed' changed files, which are not all whole numbers"
      exit 1
    fi
  done
  local lines=$((additions + deletions)) large=false
  if [ "$changed" -ge "$LARGE_FILES" ] || [ "$lines" -ge "$LARGE_LINES" ]; then
    large=true
  fi
  local size="$changed changed files and $lines changed lines (large is $LARGE_FILES files or $LARGE_LINES lines)"
  case $large/$has in
    true/true) echo "#$number is large, $size, and carries $LABEL already" ;;
    false/false) echo "#$number is not large, $size, and carries no $LABEL" ;;
    true/false)
      # A large pull request without the label gets no approval-time run, so a write GitHub
      # refused at every attempt fails the step: the rule would otherwise lapse unseen.
      if ! gh_read gh api --method POST "repos/$GITHUB_REPOSITORY/issues/$number/labels" \
        -f "labels[]=$LABEL" --silent; then
        echo "::error::GitHub refused the label $LABEL on #$number at every attempt gh-read.sh made, so an approval of it would run no slow suite before the merge queue; it has $size"
        exit 1
      fi
      echo "#$number is large, $size: labelled $LABEL, so an approval runs the slow suites Bazel's selection picks for it"
      ;;
    false/true)
      # A label left on costs one approval-time run and blocks nothing, so a refusal only warns.
      if ! gh_read gh api --method DELETE "repos/$GITHUB_REPOSITORY/issues/$number/labels/$LABEL" \
        --silent; then
        echo "::warning::GitHub refused to take $LABEL off #$number at every attempt gh-read.sh made, so its next approval runs the slow suites although it has $size"
        return 0
      fi
      echo "#$number is not large, $size: took $LABEL off"
      ;;
  esac
}

# earlier_runs: one line `<run id> <status> <conclusion>` for each run of large-pr-lanes.yaml at
# HEAD_SHA older than this one, oldest first, read off its job named ci-ok (a review that ran no
# ci-ok, its job skipped under another name, has neither field). Returns 77 for a permanent
# read refusal, 1 for other read failures, 2 when the run IDs could not be sorted, and 3 for an
# incomplete, capped or otherwise invalid run list.
earlier_runs() {
  local pages runs ordered id state
  pages=$(gh_read gh api --paginate \
    "repos/$GITHUB_REPOSITORY/actions/runs?event=pull_request_review&head_sha=$HEAD_SHA&per_page=100") ||
    return $(( $? == 77 ? 77 : 1 ))
  if ! runs=$(jq -sr -L "$script_dir" --arg path "$WORKFLOW_PATH" --argjson current "$GITHUB_RUN_ID" '
    include "workflow-run-pages";
    complete_workflow_runs | select(.path == $path and .id < $current) | .id' <<<"$pages"); then
    echo "::error::cannot use the approval-time runs at $HEAD_SHA: the workflow-run list is incomplete or invalid (see the completeness error above)" >&2
    return 3
  fi
  ordered=$(sort -n <<<"$runs") || {
    echo "::error::large-pr-lanes.sh: could not sort the approval-time runs at $HEAD_SHA" >&2
    return 2
  }
  while read -r id; do
    [ -n "$id" ] || continue
    state=$(gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$id/jobs?filter=latest&per_page=30" \
      --jq '.jobs[] | select(.name == "ci-ok") | "\(.status) \(.conclusion // "-")"') ||
      return $(( $? == 77 ? 77 : 1 ))
    echo "$id $state"
  done <<<"$ordered"
}

# to_follow <rows of earlier_runs>: the run an approval follows, or nothing: the earliest whose
# ci-ok is still open (it tests, or follows one that does) or concluded success. `lead` chooses by
# it and `hold` chooses again by it, so the two cannot choose differently from the same rows.
to_follow() {
  awk '$2 == "completed" && $3 == "success" || $2 ~ /^(queued|in_progress|waiting|pending|requested)$/ { print $1; exit }' \
    <<<"$1"
}

# rerun_lines <rows of earlier_runs>: one `gh run rerun <id> --failed` for each run whose ci-ok
# concluded and did not pass, oldest first, which is the order they must be re-run in: each run
# after the first followed it, and follows the earliest run open or passed when it runs again.
# `gh run rerun` takes one run, and refuses a run still running (HTTP 403).
rerun_lines() {
  awk '$2 == "completed" && $3 != "success" { printf "gh run rerun %s --failed; ", $1 }' <<<"$1"
}

# remedy [<rows of earlier_runs>, or `-` when the list is unavailable]: what to re-run, and in what
# order, once this run's ci-ok has failed or may: every approval-time run at this head whose ci-ok
# failed, oldest first, this one among them, then each later one. Without rows it reads them again,
# since by the time a run fails the runs before it may have failed too (a follower of a follower).
remedy() {
  local rows earlier
  if [ $# -gt 0 ]; then
    rows=$1
  elif ! rows=$(earlier_runs); then
    rows=-
  fi
  if [ "$rows" = - ]; then
    earlier="first each earlier one whose ci-ok failed (the runs at this head could not be read, sorted or listed whole, so they are not named here), then "
  else
    earlier=$(rerun_lines "$rows")
  fi
  printf '%s' "Re-run, oldest first and each once it has ended (GitHub refuses a re-run of a run still running, HTTP 403), every approval-time run at $HEAD_SHA whose ci-ok failed: ${earlier}gh run rerun $GITHUB_RUN_ID --failed (this run), and then each later one the same way. A run that followed another does not take that run's next verdict on its own: re-run, it follows the earliest earlier run that is open or passed, so the run it followed goes first."
}

permanent_refusal() { echo "::error::GitHub permanently refused $1. $(remedy -)" >&2; }

lead() {
  need GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID HEAD_SHA GITHUB_OUTPUT
  local rows follow status=0
  rows=$(earlier_runs) || status=$?
  if [ "$status" -ne 0 ]; then
    if [ "$status" -eq 77 ]; then
      permanent_refusal "the approval-time runs at $HEAD_SHA"
      return 1
    fi
    if [ "$status" -ne 1 ]; then
      printf '%s\n' "$(remedy -)" >&2
      return "$status"
    fi
    echo "::warning::GitHub refused the approval-time runs at $HEAD_SHA at every attempt gh-read.sh made, so this approval runs the suites itself. If another approval-time run is testing this head, this run's call of ci.yaml waits behind it in ci.yaml's concurrency group (ci-<merge commit>), which keeps it waiting rather than cancelling it (cancel-in-progress is false), lists no job meanwhile, and runs every suite once that run ends; this run's ci-ok then fails $HOLD_START_LIMIT s after this job ends. $(remedy -)"
    echo "run=true" >>"$GITHUB_OUTPUT"
    return 0
  fi
  follow=$(to_follow "$rows")
  if [ -n "$follow" ]; then
    echo "run $follow, an approval-time run at $HEAD_SHA, is open or passed: this approval follows it and runs no suite of its own"
    echo "run=false" >>"$GITHUB_OUTPUT"
    return 0
  fi
  echo "no approval-time run at $HEAD_SHA is open or passed: this approval runs the suites"
  echo "run=true" >>"$GITHUB_OUTPUT"
}

conclude() {
  echo "$1 concluded $2: $3"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    printf '%s\n' "This ci-ok is the verdict of the approval-time run of a large pull request: [$1]($3), $4, concluded $2 (.github/ci-notes/ci.md#a-large-pull-request-runs-its-slow-suites-once-at-the-approved-head)." \
      >>"$GITHUB_STEP_SUMMARY"
  fi
  [ "$2" = success ] && return 0
  echo "::error::$1 concluded $2, so this ci-ok fails: that job's own log names the jobs that failed. $(remedy)"
  return 1
}

# read_jobs <run id>: one tab-separated row per job of that run, its newest execution
# (`filter=latest`): name, status, conclusion, attempt, URL. Returns 77 for a permanent refusal
# and the old failure status 1 otherwise. Both reads of a run's jobs here take 30 jobs to a page
# and follow every page of the approval-time run, including the jobs of its called ci.yaml.
read_jobs() {
  local status
  gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$1/jobs?filter=latest&per_page=30" \
    --jq '.jobs[] | [.name, .status, (.conclusion // "-"), (.run_attempt | tostring), .html_url] | @tsv' && return 0
  status=$?
  [ "$status" -ne 77 ] || return 77
  echo "::warning::GitHub refused run $1's jobs at every attempt gh-read.sh made; reading again in $HOLD_POLL s" >&2
  return 1
}

# caller_rows <jobs> <field test>: the rows of this run's jobs that belong to CALLER's called
# workflow, less its own ci-ok, that the awk test keeps; `wc -l` of them.
caller_rows() {
  awk -F'\t' -v caller="$CALLER / " -v want="$CALLER / ci-ok" \
    "index(\$1, caller) == 1 && \$1 != want && ($2)" <<<"$1" | wc -l
}

# hold_caller <jobs> <attempt floor>: this approval runs the suites, so the verdict is
# ci.yaml's own ci-ok under CALLER. Its first pass reads the eligible <jobs> hold handed it.
# A verdict of this attempt decides. One of an earlier attempt decides only when no job of
# CALLER ran in this attempt (a re-run of this job alone), and never below the supplied attempt
# floor: when its jobs re-ran, ci.yaml's ci-ok re-runs after them, and until GitHub creates it
# the newest one listed is the earlier attempt's.
# The floor is the successful lead's attempt, or the current attempt when no lead is listed.
# It applies to the initial rows and every later read.
hold_caller() {
  local want="$CALLER / ci-ok" ended=0 jobs=$1 floor=$2 verdict status conclusion attempt url read_status
  while true; do
    verdict=$(awk -F'\t' -v want="$want" '$1 == want' <<<"$jobs")
    attempt=''
    if [ -n "$verdict" ]; then
      IFS=$'\t' read -r _ status conclusion attempt url <<<"$verdict"
      if [ "$status" = completed ] &&
        { [ "$attempt" = "$GITHUB_RUN_ATTEMPT" ] || [ "$(caller_rows "$jobs" "\$4 == $GITHUB_RUN_ATTEMPT")" -eq 0 ]; }; then
        conclude "$want" "$conclusion" "$url" "which ran every job Bazel's selection picked for this change, its slow suites among them"
        return
      fi
    fi
    # GitHub creates ci.yaml's ci-ok only once its needs have ended, so a moment with every job
    # of CALLER completed and no verdict of this attempt listed is normal; the same reading
    # several reads in a row is a run that will not reach one. A verdict of this attempt that is
    # listed is not completed here (a completed one concluded above): it is queued, waiting for a
    # runner, or running, so the run is reaching its verdict and no read counts, however long the
    # runner takes. This job's timeout-minutes bounds a verdict that never ends.
    if [ "$attempt" = "$GITHUB_RUN_ATTEMPT" ]; then
      ended=0
    elif [ "$(caller_rows "$jobs" '$2 != "completed"')" -eq 0 ]; then
      ended=$((ended + 1))
      if [ "$ended" -ge "$HOLD_ENDED_READS" ]; then
        echo "::error::no job of $CALLER is open and $want has not concluded on attempt $GITHUB_RUN_ATTEMPT, $ended reads in a row, so this run reaches no verdict and this ci-ok fails. $(remedy)"
        return 1
      fi
    else
      ended=0
    fi
    sleep "$HOLD_POLL"
    until jobs=$(read_jobs "$GITHUB_RUN_ID"); do
      read_status=$?
      if [ "$read_status" -eq 77 ]; then
        permanent_refusal "run $GITHUB_RUN_ID's jobs while waiting for $want"
        return 1
      fi
      sleep "$HOLD_POLL"
    done
    jobs=$(awk -F'\t' -v floor="$floor" '$4 >= floor' <<<"$jobs")
  done
}

# hold_follow: `lead` chose to follow the approval-time run already at this head, so this job
# concludes as that run's ci-ok does. The run is chosen once, by to_follow, and kept.
hold_follow() {
  local followed rows jobs status conclusion url read_status
  until rows=$(earlier_runs); do
    read_status=$?
    if [ "$read_status" -eq 77 ]; then
      permanent_refusal "the approval-time runs at $HEAD_SHA while selecting a run to follow"
      return 1
    fi
    if [ "$read_status" -ne 1 ]; then
      printf '%s\n' "$(remedy -)" >&2
      return "$read_status"
    fi
    echo "::warning::GitHub refused the approval-time runs at $HEAD_SHA at every attempt gh-read.sh made; reading again in $HOLD_POLL s"
    sleep "$HOLD_POLL"
  done
  followed=$(to_follow "$rows")
  if [ -z "$followed" ]; then
    echo "::error::$CALLER is skipped, so this approval follows the approval-time run at $HEAD_SHA, and none of that head's runs is open or passed now: the one it followed failed or was cancelled. $(remedy "$rows")"
    return 1
  fi
  echo "following run $followed, the approval-time run at $HEAD_SHA"
  while true; do
    if jobs=$(read_jobs "$followed"); then
      IFS=$'\t' read -r _ status conclusion _ url < <(awk -F'\t' '$1 == "ci-ok"' <<<"$jobs") || status=''
      if [ "$status" = completed ]; then
        conclude "the ci-ok of run $followed" "$conclusion" "$url" "the approval-time run at this head that this approval follows"
        return
      fi
    else
      read_status=$?
      if [ "$read_status" -eq 77 ]; then
        permanent_refusal "run $followed's jobs while following its ci-ok"
        return 1
      fi
    fi
    sleep "$HOLD_POLL"
  done
}

# hold judges lead before caller rows: a new decision cannot borrow old work, while an older
# successful lead proves a hold-only rerun may keep its caller or follower decision.
hold() {
  need GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID GITHUB_RUN_ATTEMPT CALLER HEAD_SHA
  local started='' jobs lead status conclusion attempt url floor read_status
  echo "waiting for this approval's verdict at $HEAD_SHA (attempt $GITHUB_RUN_ATTEMPT)"
  while true; do
    if jobs=$(read_jobs "$GITHUB_RUN_ID"); then
      lead=$(awk -F'\t' '$1 == "lead"' <<<"$jobs")
      status='' conclusion='' attempt='' url=''
      if [ -n "$lead" ]; then
        IFS=$'\t' read -r _ status conclusion attempt url <<<"$lead"
      fi
      if [ -n "$lead" ] && [ "$status" != completed ]; then
        started=''
      else
        if [ "$attempt" = "$GITHUB_RUN_ATTEMPT" ] && [ "$conclusion" != success ]; then
          echo "::error::lead concluded $conclusion: $url, so this ci-ok fails without a run decision. $(remedy)"
          return 1
        fi
        if [ -z "$lead" ] || [ "$conclusion" = success ]; then
          floor=${attempt:-$GITHUB_RUN_ATTEMPT}
          jobs=$(awk -F'\t' -v floor="$floor" '$4 >= floor' <<<"$jobs")
          if [ -n "$(awk -F'\t' -v caller="$CALLER / " 'index($1, caller) == 1' <<<"$jobs")" ]; then
            hold_caller "$jobs" "$floor"
            return
          fi
          if [ -n "$lead" ] &&
            [ -n "$(awk -F'\t' -v caller="$CALLER" '$1 == caller && $3 == "skipped"' <<<"$jobs")" ]; then
            hold_follow
            return
          fi
        fi
        [ -n "$started" ] || started=$SECONDS
        if [ $((SECONDS - started)) -ge "$HOLD_START_LIMIT" ]; then
          if [ -z "$lead" ]; then
            echo "::error::lead is not listed and no current-attempt job of $CALLER proves its run decision after $HOLD_START_LIMIT s, so this ci-ok fails for the missing lead decision. $(remedy)"
          elif [ "$conclusion" != success ]; then
            echo "::error::lead from attempt $attempt concluded $conclusion: $url, and no current lead decision is listed after $HOLD_START_LIMIT s, so this ci-ok fails. $(remedy)"
          else
            echo "::error::no job of $CALLER is listed $HOLD_START_LIMIT s after lead ended, neither its jobs nor its skip, so this ci-ok fails: the caller was cancelled, or it waits behind another approval-time run of this merge commit in ci.yaml's concurrency group, which keeps it waiting rather than cancelling it and starts it, running every suite, once that run ends. $(remedy)"
          fi
          return 1
        fi
      fi
    else
      read_status=$?
      if [ "$read_status" -eq 77 ]; then
        permanent_refusal "run $GITHUB_RUN_ID's jobs before its caller was selected"
        return 1
      fi
    fi
    sleep "$HOLD_POLL"
  done
}

mode=${1:-}
case $mode in
  label) label ;;
  lead) lead ;;
  hold) hold ;;
  *)
    echo "::error::usage: large-pr-lanes.sh label|lead|hold"
    exit 2
    ;;
esac
