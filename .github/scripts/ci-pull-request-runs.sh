#!/usr/bin/env bash
# same-head: find an earlier non-cancelled work run at this PR head, or warn and do work
# when any required read is unusable. A draft/router/skip run is never a work source.
# Work means every ci.yaml job except changes, ci-ok, pr-title and changelog-fragments.
# A work source has an executing step or an assigned runner, not just a queued router.
# Missing execution data is an unusable read, not evidence that no work ran.
# cancel: take complete live lists around three current-head reads. Cancel only this PR's
# older-created, older-head runs when all reads name our head. A rerun never self-cancels;
# a late first attempt can self-cancel only after a fast-forward comparison. Log every decision.
# GH_TOKEN needs actions:read for same-head, actions:write for cancel. gh-read.sh owns retries
# and the STEP_TIMEOUT_MINUTES/JOB_TIMEOUT_MINUTES deadline. No read failure proves an absence.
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
  *) echo "::error::ci-pull-request-runs.sh takes cancel or same-head, not '$mode'"; exit 2 ;;
esac
pull=$(jq -c .pull_request "$GITHUB_EVENT_PATH")
number=$(jq -r .number <<<"$pull")
head=$(jq -r .head.sha <<<"$pull")
branch=$(jq -r .head.ref <<<"$pull")
before=$(jq -r '.before // ""' "$GITHUB_EVENT_PATH")
fork=$(jq -r --arg repository "$GITHUB_REPOSITORY" '.head.repo.full_name != $repository' <<<"$pull")
runs_route="repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs"
read -r -d '' run_tests <<'JQ' || true
def of_pull($pull): .event == "pull_request" and .created_at >= ($pull.created_at // "")
  and if (.pull_requests // []) != [] then any(.pull_requests[]; .number == $pull.number)
      else .head_repository.full_name == $pull.head.repo.full_name and .head_branch == $pull.head.ref end;
def created_before($run): .created_at < $run.created_at or (.created_at == $run.created_at and .id < $run.id);
JQ
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

this_run() {
  local found
  found=$(jq -c -n --argjson id "$GITHUB_RUN_ID" 'first(inputs | select(.id == $id)) // empty' "$1")
  if [ -z "$found" ]; then
    found=$(gh_read gh api "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID") || return 1
  fi
  jq -e '(.id | type) == "number" and (.created_at | type) == "string"' <<<"$found" >/dev/null || return 1
  printf '%s\n' "$found"
}

if [ "$mode" = same-head ]; then
  refused() {
    echo "::warning title=same-head read refused::GitHub refused or returned an unusable read of $1 at $head, so this run does its work"
    echo "same_head_run=refused" >> "$GITHUB_OUTPUT"
    exit 0
  }
  echo "concurrency group: ci-$number-$head"
  gh_runs_list "$runs_route?event=pull_request&head_sha=$head&per_page=100" > "$work/at-head" || refused "this pull request's runs"
  if ! jq -e -s --arg head "$head" 'all(.[];
    .event == "pull_request" and .head_sha == $head and (.created_at | type) == "string"
    and (.status != "completed" or (.conclusion | IN("success", "failure", "cancelled", "skipped",
      "neutral", "timed_out", "action_required", "startup_failure", "stale")))
    and (.status | type) == "string" and (.run_attempt | type) == "number"
    and (.pull_requests | type) == "array")' "$work/at-head" >/dev/null; then
    refused "this pull request's malformed run list"
  fi
  self=$(this_run "$work/at-head") || refused 'this run'
  for id in $(jq -r -s --argjson pull "$pull" --argjson self "$self" "$run_tests"'
    sort_by(.created_at, .id) | .[] | select(of_pull($pull) and .id != $self.id and .conclusion != "cancelled"
      and created_before($self)) | .id' "$work/at-head"); do
    gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$id/jobs?filter=latest&per_page=100" \
      > "$work/pages" || refused "run $id's latest-attempt jobs"
    # Keep the page envelopes until their counts and rows have been checked. In particular,
    # an absent changes row is not evidence that changes is still running.
    if ! jq -e -s '
      length > 0 and all(.[]; type == "object" and (.total_count | type) == "number"
        and .total_count >= 0 and .total_count == (.total_count | floor) and (.jobs | type) == "array")
      and (map(.total_count) | unique | length) == 1
      and ([.[].jobs[].id] | unique | length) == .[0].total_count
      and all(.[].jobs[]; (.id | type) == "number" and (.name | type) == "string" and (.name | length) > 0
        and (.status | IN("queued", "waiting", "pending", "in_progress", "completed"))
        and (.status != "completed" or (.conclusion | IN("success", "failure", "cancelled", "skipped",
          "neutral", "timed_out", "action_required", "startup_failure", "stale"))))
      and all(.[].jobs[]; (.runner_id == null or (.runner_id | type) == "number")
        and (.steps == null or ((.steps | type) == "array" and all(.steps[];
          type == "object" and (.started_at == null or (.started_at | type) == "string")))))
      and ([.[].jobs[] | select(.name == "changes")] | length) == 1
      ' "$work/pages" >/dev/null; then
      refused "run $id's incomplete or malformed latest-attempt jobs"
    fi
    jq -c '.jobs[]' "$work/pages" > "$work/jobs"
    state=$(jq -r --argjson id "$id" 'select(.id == $id) | .status' "$work/at-head")
    if [ "$state" = completed ] && ! jq -e -s 'all(.[]; .status == "completed")' "$work/jobs" >/dev/null; then
      refused "completed run $id's nonterminal latest-attempt jobs"
    fi
    if ! why=$(jq -r -s 'def top: split(" / ")[0] | sub(" \\(.*\\)$"; "");
      def work: .name | top | IN("changes", "ci-ok", "pr-title", "changelog-fragments") | not;
      # true: started; false: known not started; null: execution cannot be determined.
      def execution:
        if (.status | IN("queued", "waiting", "pending")) or .conclusion == "skipped" then false
        elif (.runner_id // 0) > 0 or any(.steps[]?;
          (.status | IN("in_progress", "completed")) and .conclusion != "skipped"
          and (.started_at | type) == "string" and .started_at != "") then true
        elif has("runner_id") and (.runner_id == 0 or
          (.runner_id == null and (.steps | type) == "array" and all(.steps[];
            (.status | IN("queued", "waiting", "pending")) or .conclusion == "skipped"
            or (has("started_at") and (.started_at == null or .started_at == ""))))) then false
        else null end;
      first(.[] | select(work and execution == true)
        | "its work job \(.name) is \(.conclusion // .status)")
      // if any(.[]; work and execution == null) then error("work execution metadata is unavailable")
         else empty end' "$work/jobs"); then
      refused "run $id's work execution metadata"
    fi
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
list_live() {
  # Live statuses can change between requests. Select them only after a complete branch/event read.
  : > "$1"
  if ! gh_runs_list "$runs_route?event=pull_request&branch=$branch_query&per_page=100" > "$1.all"; then
    echo "::error::GitHub refused the complete list of the branch's pull request runs"
    return 1
  fi
  jq -c 'select(.status | IN("in_progress", "requested", "queued", "pending", "waiting"))' "$1.all" > "$1"
}
reads=()
read_refused=false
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
since=$(_gh_read_utc "$((started - 60))")
created=$(_gh_read_utc "$((started - 86400))")
if ! gh_runs_list --since "$created" "$runs_route?event=pull_request&branch=$branch_query&status=completed&per_page=100" > "$work/completed"; then
  echo "::error::GitHub refused the list of the branch's completed runs at every attempt"
  : > "$work/completed"
  failed=1
fi
echo "later list taken at $(now)"
read_head 3
listed=$(jq -c -n --arg since "$since" '
  [inputs] as [$first, $later, $done]
  | ($first + $later | group_by(.id) | map(.[-1] + {live: true})) as $live
  | $live + [$done[] | select(.updated_at >= $since) | select(.id as $id | $live | all(.id != $id)) | . + {live: false}]
  | sort_by(.created_at, .id) | .[]' <(jq -s . "$work/first") <(jq -s . "$work/later") <(jq -s . "$work/completed"))
if ! self=$(this_run <(printf '%s\n' "$listed")); then
  echo "::error::GitHub refused this run's read, so it cannot tell which runs are older and cancels nothing"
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
    case ${code:-none} in 2?? | 4??) break ;; esac
    [ "$status" -ne 75 ] || break
    [ "$try" -eq 3 ] || sleep $((try * ${GH_RETRY_SECONDS:-10}))
  done
  case ${code:-none} in
    2??) echo "cancel answer: run $id: $code cancelled" ;;
    409)
      echo "cancel answer: run $id: 409 ended before the cancel (409)"
      echo "::notice::run $id ended before the cancel (409): GitHub answers that it has completed"
      ;;
    403)
      if [ "$fork" = true ]; then
        echo "cancel answer: run $id: 403 refused, a fork's read-only token"
        echo "::warning::GitHub refused the cancel of run $id (403): this fork's pull request has a read-only token, so that older head runs to its end"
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
    decision='spared: a head read was refused'
  elif [ "$agree" = false ]; then
    decision='spared: the head reads disagree'
  elif [ "$x" != "$head" ]; then
    decision="spared: the head reads give $x, not this run's head (a late event or a stale read)"
  elif [ "$sha" = "$head" ]; then
    decision='spared: same head as this run'
  elif [ "$later" = true ]; then
    decision='spared: created after this run'
  elif [ "$live" != true ]; then
    decision='ended before the cancel'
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
    echo 'this run: cancel'
    force_cancel "$GITHUB_RUN_ID" "$GITHUB_RUN_ATTEMPT"
  else
    echo "this run: spared: $x is no fast-forward descendant of its head (GitHub's compare answers $compared)"
  fi
fi
exit "$failed"
