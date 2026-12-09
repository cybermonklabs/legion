#!/usr/bin/env bash
# The reads and the cancel of a pull request's runs of ci.yaml, on every pull_request run
# (.github/ci-notes/ci.md#the-same-head-read-and-the-skip-run and
# .github/ci-notes/ci.md#the-cancel-of-a-pull-requests-older-heads say why). Two modes:
#
# `same-head`, which the changes job's step "Read whether another run at this head does or did its
# work" runs on a pull_request run: whether another run of this pull request at this run's head does
# or did this run's work. It prints the concurrency group this run evaluated, `ci-<number>-<head>`,
# lists the runs at its head (whole, below) and counts one, other than this run, that did not end
# cancelled, was created before this run, and either has a `changes` job that has not completed or
# shows, in its latest attempt's jobs, a `changes` that succeeded and a work job that did not end
# skipped: any job but changes, ci-ok, pr-title and changelog-fragments, the four a skip run starts,
# each read by its top-level name (`<caller> / <job>` is the caller's, `<job> (<variant>)` the
# job's). A run created after this one waits behind it in the group, so it never counts; a skip run
# starts no work job, and a run whose `changes` did not succeed planned none (a job that runs on
# `!cancelled()` after it did no work of the plan), so neither counts. A draft's run does the work,
# so the run that marking the draft ready starts at its head counts it, whether its ci-ok still
# runs or has ended.
# The first that counts is written as `same_head_run=<its id>`, with a notice naming it and why;
# none writes nothing. A read GitHub refuses at every attempt of gh-read.sh, and a list of the runs
# at the head that cannot be read whole, writes no skip, fails nothing, and warns, word for word:
# `GitHub refused the read of this pull request's runs at <head>, so this run does its work` (title
# `same-head read refused`).
#
# `cancel`, the step "Cancel the runs of this pull request's older heads" of the changelog-fragments
# job: force-cancels a waiting or running run of this pull request only when it tests an older
# head. In this order: the first list of the branch's runs in each live status (in_progress first,
# then requested, queued, pending and waiting, each whole); the first read of the pull request's
# head; ten seconds; the second read; the later list, and the branch's completed runs created in
# the 24 hours before the step (those updated in the minute before the step or since); `later list
# taken at <time>`; the third read. Only when the three reads give this run's own head does it
# cancel another run, and then each listed run of an other head created before this run (by
# created_at, then id; a re-run keeps both), whichever list holds it; a run the completed answer
# alone holds is logged `ended before the cancel` and not asked. It never cancels a run created after
# this one. When the three reads agree on another head X, it cancels no other run, and cancels
# itself only on attempt 1 when X is a fast-forward descendant of its head (GitHub's compare answers
# `ahead`) and not the event's `before`. When they disagree, or one is refused, it cancels nothing.
# A 202 is a cancel; a 409 a notice, `ended before the cancel (409)`; a 403 on a fork's pull
# request, whose token is read-only, a warning; any other refused cancel, and any refused read or
# list that cannot be read whole, an error that fails the step once every cancel it decided was
# asked. A cancel is asked up to three times while GitHub answers no 2xx or 4xx.
#
# Every runs list goes through gh-runs-list.sh's gh_runs_list, which reads it whole or refuses it:
# GitHub lists at most 1000 runs for one filtered query, though its total_count counts them all, so
# a list cut at that cap would hide an older run and read as a run that does not exist.
#
# A run is of this pull request when it is a pull_request run created at or after the pull
# request's created_at whose `pull_requests` names this number, or, where that list is empty (a
# fork's pull request), whose head repository and branch are the pull request's: GitHub lists an
# open pull request under every run of its branch, a closed one's runs among them.
#
# The lines it prints (ci-pull-request-runs.test.sh holds each; <time> is RFC 3339 UTC):
#   this run: run <id> attempt <n> head <sha> before <sha|none>
#   head read <k>: <sha|refused>
#   later list taken at <time>
#   run <id> attempt <n> head <sha> created <time>: cancel | spared: <reason> | ended before the cancel
#   cancel request: run <id> attempt <n> at <time>
#   cancel answer: run <id>: <HTTP status> <outcome>
#   this run: cancel | this run: spared: <reason>
#
# Its environment: the mode as its argument; GITHUB_EVENT_PATH (a pull_request event's payload),
# GITHUB_REPOSITORY, GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT and GITHUB_OUTPUT, as Actions sets them;
# GH_TOKEN, the job's token (actions: read for same-head, actions: write for cancel), and
# STEP_TIMEOUT_MINUTES or JOB_TIMEOUT_MINUTES for gh-read.sh's wait.
#
# Run as the step runs it: .github/scripts/ci-pull-request-runs.sh <cancel|same-head>
# Its tests are in ci-pull-request-runs.test.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"
# shellcheck source=.github/scripts/gh-runs-list.sh
source "$script_dir/gh-runs-list.sh"

mode=${1:-}
case $mode in
  cancel | same-head) ;;
  *)
    echo "::error::ci-pull-request-runs.sh takes one mode, cancel or same-head, not '$mode'"
    exit 2
    ;;
esac

pull=$(jq -c .pull_request "$GITHUB_EVENT_PATH")
number=$(jq -r .number <<<"$pull")
head=$(jq -r .head.sha <<<"$pull")
branch=$(jq -r .head.ref <<<"$pull")
before=$(jq -r '.before // ""' "$GITHUB_EVENT_PATH")
fork=$(jq -r --arg repository "$GITHUB_REPOSITORY" '.head.repo.full_name != $repository' <<<"$pull")
runs_route="repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs"

# The jq functions over a run: of_pull, of this pull request (the header says what that is), and
# created_before($run), earlier than $run by created_at, then id.
read -r -d '' run_tests <<'JQ' || true
def of_pull($pull): .event == "pull_request" and .created_at >= ($pull.created_at // "")
  and if (.pull_requests // []) != [] then any(.pull_requests[]; .number == $pull.number)
      else .head_repository.full_name == $pull.head.repo.full_name and .head_branch == $pull.head.ref end;
def created_before($run): .created_at < $run.created_at or (.created_at == $run.created_at and .id < $run.id);
JQ

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# this_run <file of runs, one JSON object a line>: this run's own object, from the file or, when
# the lists missed it, from its own read; nothing when that read is refused.
this_run() {
  local found
  found=$(jq -c -n --argjson id "$GITHUB_RUN_ID" 'first(inputs | select(.id == $id)) // empty' "$1")
  if [ -z "$found" ]; then
    found=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID") || return 1
  fi
  printf '%s\n' "$found"
}

if [ "$mode" = same-head ]; then
  refused() {
    echo "::warning title=same-head read refused::GitHub refused the read of this pull request's runs at $head, so this run does its work"
    exit 0
  }
  echo "concurrency group: ci-$number-$head"
  gh_runs_list "$runs_route?event=pull_request&head_sha=$head&per_page=100" > "$work/at-head" || refused
  self=$(this_run "$work/at-head") || refused
  for id in $(jq -r -s --argjson pull "$pull" --argjson self "$self" "$run_tests"'
    sort_by(.created_at, .id) | .[] | select(of_pull($pull) and .id != $self.id and .conclusion != "cancelled"
      and created_before($self)) | .id' "$work/at-head"); do
    gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$id/jobs?filter=latest&per_page=100" --jq '.jobs[]' \
      > "$work/jobs" || refused
    why=$(jq -r -s 'def top: split(" / ")[0] | sub(" \\(.*\\)$"; "");
      if map(select(.name == "changes" and .status == "completed")) == [] then "its changes job has not completed"
      elif any(.[]; .name == "changes" and .conclusion != "success") then empty
      else first(.[] | select((.name | top | IN("changes", "ci-ok", "pr-title", "changelog-fragments") | not)
        and .conclusion != "skipped") | "its work job \(.name) is \(.conclusion // .status)") // empty end' "$work/jobs")
    if [ -n "$why" ]; then
      echo "same_head_run=$id" >> "$GITHUB_OUTPUT"
      echo "::notice title=same-head run::run $id of this pull request at $head does or did this run's work ($why), so this run starts none and its ci-ok takes run $id's"
      exit 0
    fi
  done
  echo "no other run of this pull request at $head does or did this run's work, so this run does it"
  exit 0
fi

started=$(date -u +%s)
now() { date -u +%Y-%m-%dT%H:%M:%SZ; }
failed=0
echo "this run: run $GITHUB_RUN_ID attempt $GITHUB_RUN_ATTEMPT head $head before ${before:-none}"
branch_query=$(jq -rn --arg branch "$branch" '$branch | @uri')

# list_live <file>: every run of the branch in a live status, one JSON object a line, into <file>;
# fails when GitHub refused a status's list at every attempt, after asking for the others.
list_live() {
  local status refusals=0
  : > "$1"
  for status in in_progress requested queued pending waiting; do
    if ! gh_runs_list "$runs_route?event=pull_request&branch=$branch_query&status=$status&per_page=100" >> "$1"; then
      echo "::error::GitHub refused the list of the branch's $status runs at every attempt"
      refusals=1
    fi
  done
  return "$refusals"
}

reads=()
read_refused=false
# read_head <k>: the k-th read of the pull request's head.
read_head() {
  local sha
  if sha=$(gh_read gh api "repos/$GITHUB_REPOSITORY/pulls/$number" --jq .head.sha) && [[ $sha =~ ^[0-9a-f]{40}$ ]]; then
    echo "head read $1: $sha"
    reads+=("$sha")
  else
    echo "head read $1: refused"
    echo "::error::head read $1 of pull request #$number was refused at every attempt, so this run cancels nothing"
    reads+=(refused)
    read_refused=true
    failed=1
  fi
}

list_live "$work/first" || failed=1
read_head 1
sleep 10
read_head 2
list_live "$work/later" || failed=1
since=$(date -u -d "@$((started - 60))" +%Y-%m-%dT%H:%M:%SZ)
created=$(date -u -d "@$((started - 86400))" +%Y-%m-%dT%H:%M:%SZ)
if ! gh_runs_list --since "$created" "$runs_route?event=pull_request&branch=$branch_query&status=completed&per_page=100" \
  > "$work/completed"; then
  echo "::error::GitHub refused the list of the branch's completed runs at every attempt"
  : > "$work/completed"
  failed=1
fi
echo "later list taken at $(now)"
read_head 3

# The runs of the lists, one a line, by creation: a live run as the later list last saw it, then a
# run the completed answer alone holds (updated since a minute before the step started), marked
# not live.
listed=$(jq -c -n --arg since "$since" '
  [inputs] as [$first, $later, $done]
  | ($first + $later | group_by(.id) | map(.[-1] + {live: true})) as $live
  | $live + [$done[] | select(.updated_at >= $since) | select(.id as $id | $live | all(.id != $id)) | . + {live: false}]
  | sort_by(.created_at, .id) | .[]' <(jq -s . "$work/first") <(jq -s . "$work/later") <(jq -s . "$work/completed"))

if ! self=$(this_run <(printf '%s\n' "$listed")); then
  echo "::error::GitHub refused the read of this run at every attempt, so it cannot tell which runs are older, and cancels nothing"
  failed=1
  self=''
fi
x=${reads[0]}
agree=true
for sha in "${reads[@]}"; do
  [ "$sha" = "$x" ] || agree=false
done
[ "$read_refused" = false ] || agree=false
if [ "$read_refused" = false ] && [ "$agree" = false ]; then
  echo "::notice::the three head reads disagree (${reads[*]}), so this run cancels nothing"
fi

# force_cancel <id> <attempt>: asks GitHub to force-cancel run <id> and says what it answered.
force_cancel() {
  local id=$1 attempt=$2 try status code=''
  echo "cancel request: run $id attempt $attempt at $(now)"
  for try in 1 2 3; do
    status=0
    gh_wait_reset --stderr "$work/cancel.err" gh api -i -X POST "repos/$GITHUB_REPOSITORY/actions/runs/$id/force-cancel" \
      > "$work/cancel.out" || status=$?
    if [ "$status" -eq 0 ]; then
      code=$(sed -n 's/^HTTP\/[^ ]* \([0-9][0-9][0-9]\).*/\1/p' "$work/cancel.out" | tail -n 1)
    else
      cat "$work/cancel.err" >&2
      code=$(grep -o '(HTTP [0-9][0-9][0-9])' "$work/cancel.err" | tail -n 1 | tr -dc 0-9 || true)
    fi
    case ${code:-none} in
      2?? | 4??) break ;;
    esac
    [ "$status" -ne 75 ] || break
    [ "$try" -eq 3 ] || sleep $((try * ${GH_RETRY_SECONDS:-10}))
  done
  case ${code:-none} in
    2??)
      echo "cancel answer: run $id: $code cancelled"
      ;;
    409)
      echo "cancel answer: run $id: 409 ended before the cancel (409)"
      echo "::notice::run $id ended before the cancel (409): GitHub answers that it has completed"
      ;;
    403)
      if [ "$fork" = true ]; then
        echo "cancel answer: run $id: 403 refused, a fork's read-only token"
        echo "::warning::GitHub refused the cancel of run $id (403): this fork's pull request has a read-only token, so that run of an older head runs to its end"
      else
        echo "cancel answer: run $id: 403 refused"
        echo "::error::GitHub refused the cancel of run $id (403): this job's token lacks actions: write"
        failed=1
      fi
      ;;
    *)
      echo "cancel answer: run $id: ${code:-none} refused"
      echo "::error::GitHub refused the cancel of run $id (${code:-no answer}) at every attempt"
      failed=1
      ;;
  esac
}

cancels=()
while IFS=$'\t' read -r id attempt sha created live ours later; do
  [ -n "$id" ] && [ "$id" != "$GITHUB_RUN_ID" ] || continue
  if [ "$ours" != true ]; then
    decision="spared: not of this pull request (another pull request's run, a fork's or a closed one's)"
  elif [ -z "$self" ]; then
    decision="spared: this run's own read was refused"
  elif [ "$read_refused" = true ]; then
    decision="spared: a head read was refused"
  elif [ "$agree" = false ]; then
    decision="spared: the head reads disagree"
  elif [ "$x" != "$head" ]; then
    decision="spared: the head reads give $x, not this run's head (a late event or a stale read)"
  elif [ "$sha" = "$head" ]; then
    decision="spared: same head as this run"
  elif [ "$later" = true ]; then
    decision="spared: created after this run"
  elif [ "$live" != true ]; then
    decision="ended before the cancel"
  else
    decision=cancel
    cancels+=("$id $attempt")
  fi
  echo "run $id attempt $attempt head $sha created $created: $decision"
done < <(jq -r --argjson pull "$pull" --argjson self "${self:-null}" "$run_tests"'
  . as $run | [.id, .run_attempt, .head_sha, .created_at, .live, of_pull($pull),
   $self != null and ($self | created_before($run))] | @tsv' <<<"$listed")

for entry in "${cancels[@]}"; do
  force_cancel "${entry% *}" "${entry#* }"
done

if [ "$agree" = true ] && [ "$x" != "$head" ] && [ -n "$self" ]; then
  if [ "$GITHUB_RUN_ATTEMPT" != 1 ]; then
    echo "this run: spared: a re-run (attempt $GITHUB_RUN_ATTEMPT) runs to its end"
  elif [ "$x" = "$before" ]; then
    echo "this run: spared: the reads give this run's before, $x"
  elif ! compared=$(gh_read gh api "repos/$GITHUB_REPOSITORY/compare/$head...$x" --jq .status); then
    echo "this run: spared: the compare of its head with $x was refused"
    echo "::error::GitHub refused the compare of $head with $x at every attempt"
    failed=1
  elif [ "$compared" = ahead ]; then
    echo "this run: cancel"
    force_cancel "$GITHUB_RUN_ID" "$GITHUB_RUN_ATTEMPT"
  else
    echo "this run: spared: $x is no fast-forward descendant of its head (GitHub's compare answers $compared)"
  fi
fi
exit "$failed"
