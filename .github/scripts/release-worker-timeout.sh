#!/usr/bin/env bash
set -euo pipefail

repo=${1:?repository}
run=${2:?run ID}
attempt=${3:?run attempt}
sha=${4:?source commit}
[[ $repo =~ ^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$ && $run =~ ^[1-9][0-9]*$ &&
   $attempt =~ ^[1-9][0-9]*$ && $sha =~ ^[0-9a-f]{40}$ ]] || exit 2

# Status 0 is a deadline, 1 a clean worker, 2 unknown evidence, 3 a conflicting
# deadline, 4 an ordinary failure, 5 an explicit worker cancellation, and 6 a
# clean worker with a cancelled sibling. A recoverable result prints its job ID.
read_worker() {
  local history=$1
  jq -Rser --arg sha "$sha" --argjson run "$run" --argjson attempt "$attempt" \
    --argjson history "$history" '
    def worker: .name | IN("worker_image", "worker_image / build");
    def id: type == "number" and . > 0 and . <= 9007199254740991 and . == floor;
    def clock: type == "string" and test("\\A[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z\\z");
    def budget_window($step; $action):
      [.steps[]? | select(.name == $step)] as $budgets |
      [.steps[]? | select(.name == $action)] as $actions |
      $budgets[0] as $budget | $actions[0] as $timed |
      if ($budgets | length) == 1 and ($actions | length) == 1 and
         $budget.status == "completed" and $budget.conclusion == "success" and
         $timed.status == "completed" and $timed.conclusion == "failure" and
         ($budget.number | id) and ($timed.number | id) and $timed.number == ($budget.number + 1) and
         ($budget.started_at | clock) and ($budget.completed_at | clock) and
         ($timed.started_at | clock) and ($timed.completed_at | clock) and
         $budget.started_at <= $budget.completed_at and $budget.completed_at <= $timed.started_at and
         $timed.started_at <= $timed.completed_at
      then [$budget.started_at, $budget.completed_at, $timed.started_at, $timed.completed_at] | join("/")
      else "-" end;
    def job: .run_id == $run and .head_sha == $sha and .status == "completed" and
      (.run_attempt | id) and (if $history then .run_attempt <= $attempt else .run_attempt == $attempt end) and
      (.conclusion | IN("success", "skipped", "failure", "cancelled", "timed_out",
        "neutral", "action_required", "stale", "startup_failure")) and
      (.id | id) and (.name | type == "string" and length > 0);
    select(contains("\u0000") | not) | fromjson |
    select(type == "array" and length > 0) |
    [.[] | (.jobs? | arrays // [])[]] as $jobs |
    (all(.[]; (.jobs | type == "array") and .total_count == ($jobs | length)) and
      ($jobs | length) == ($jobs | map(.id) | unique | length) and
      all($jobs[]; job)) as $complete |
    (any($jobs[]; .run_attempt == $attempt and (worker | not) and
      (.conclusion | IN("cancelled", "timed_out")))) as $mixed |
    [$jobs[] | select(worker)] as $workers |
    if $history then
      select($complete and ($mixed | not) and any($jobs[]; .run_attempt == $attempt) and
        ($workers | length) == ($workers | map(.run_attempt) | unique | length)) |
      $workers | max_by(.run_attempt) |
      select(.run_attempt < $attempt and .conclusion == "success") | .id
    elif ($workers | length) == 0 then
      select($complete and ($mixed | not) and ($jobs | length) > 0) | "retained"
    else
      $workers | select(length == 1) | .[0] | select(job) |
      [.id, .conclusion, (.check_run_url // "-"), $complete, $mixed,
        (any(.steps[]?; .status == "completed" and .conclusion == "failure")),
        .name, budget_window("Set the worker image deadline"; "Build and export the worker image"),
        budget_window("Set the worker archive upload deadline"; "Upload the worker archive")] | @tsv
    end'
}

verify_step_budget() {
  local phase=$1 check=$2 duration=$3 count=$4 job_id=$5 job_name=$6 window=$7
  local server=${GITHUB_SERVER_URL:-https://github.com}
  local budget_start budget_end step_start step_end budget action record marker
  case $phase in
    export)
      budget="Set the worker image deadline"; action="Build and export the worker image"
      record=RECORD_EXPORT_DEADLINE; marker="Worker image export deadline:" ;;
    upload)
      budget="Set the worker archive upload deadline"; action="Upload the worker archive"
      record=RECORD_UPLOAD_DEADLINE; marker="Worker archive upload deadline:" ;;
    *) return 2 ;;
  esac
  IFS=/ read -r budget_start budget_end step_start step_end <<< "$window"
  curl --fail --silent --show-error --max-time 20 "$check" |
    jq -Rse --argjson check_id "${check##*/}" --arg sha "$sha" --arg name "$job_name" --argjson count "$count" \
    --arg details "$server/$repo/actions/runs/$run/job/$job_id" --arg annotations "$check/annotations" '
    select(contains("\u0000") | not) | fromjson |
    .id == $check_id and .head_sha == $sha and .name == $name and .details_url == $details and
    .app.id == 15368 and .app.slug == "github-actions" and .app.owner.login == "github" and
    .status == "completed" and .conclusion == "failure" and
    .output.annotations_count == $count and .output.annotations_url == $annotations
  ' >/dev/null || return 2
  # Require the original workflow's named budget step and witness.
  gh api "repos/$repo/contents/.github/workflows/release.yaml?ref=$sha" |
    jq -er 'select(.type == "file" and .path == ".github/workflows/release.yaml" and .encoding == "base64") | .content' |
    base64 --decode |
    awk -v duration="$duration" -v budget_step="$budget" -v record="$record" '
      /^[^ ]/ { jobs = ($0 == "jobs:"); worker = 0 }
      /^  [^ ]/ { worker = jobs && ($0 == "  worker_image:"); budget = 0 }
      worker && /^      - / { budget = ($0 == "      - name: " budget_step) }
      worker && budget && /^          MAX_MINUTES: [1-9][0-9]?$/ { cap = $2; caps++ }
      worker && budget && $0 == "          " record ": \047true\047" { witnesses++ }
      END { exit !(caps == 1 && witnesses == 1 && duration <= cap) }' || return 2
  gh api "repos/$repo/actions/jobs/$job_id/logs" |
    awk -v budget_start="$budget_start" -v budget_end="$budget_end" -v step_start="$step_start" -v step_end="$step_end" \
      -v prefix="$marker " -v marker="$marker run=$run attempt=$attempt source=$sha minutes=$duration" \
      -v error="##[error]The action '$action' has timed out after $duration minutes." '
      {
        text = substr($0, length($1) + 2)
        clock = substr($1, 1, 19) "Z"
        timestamped = ($1 ~ /^[0-9:T.-]+Z$/)
        if (index(text, prefix) == 1) {
          records++
          if (text == marker && timestamped && clock >= budget_start && clock <= budget_end) matches++
        }
        if (text == error) {
          errors++
          if (timestamped && clock >= step_start && clock <= step_end) step_errors++
        }
      }
      END { exit !(records == 1 && matches == 1 && errors == 1 && step_errors == 1) }'
}

read_annotations() {
  local check=$1 limit=$2 conclusion=$3 failed_step=$4 result duration count phase window
  local job_id=${5:-} job_name=${6:-} export_window=${7:--} upload_window=${8:--}
  local server=${GITHUB_SERVER_URL:-https://github.com}
  local prefix="${GITHUB_API_URL:-https://api.github.com}/repos/$repo/check-runs/"
  [[ $check == "$prefix"* && ${check#"$prefix"} =~ ^[1-9][0-9]*$ ]] || return 2

  # Public check annotations need no token with Checks permissions.
  result=$(curl --fail --silent --show-error --max-time 20 "$check/annotations?per_page=100" |
    jq -Rser --arg limit "$limit" --arg conclusion "$conclusion" --argjson failed_step "$failed_step" \
    --arg export_window "$export_window" --arg upload_window "$upload_window" \
    --arg export_prefix "The action 'Build and export the worker image' has timed out after " \
    --arg upload_prefix "The action 'Upload the worker archive' has timed out after " \
    --arg blob "$server/$repo/blob/$sha/.github" '
    def valid: type == "object" and (.message | type == "string" and length > 0 and (contains("\u0000") | not)) and
      (.annotation_level | IN("notice", "warning", "failure"));
    def cancelled: .message | test("cancel(l)?(ed|ation)"; "i");
    def deadline: valid and .annotation_level == "failure" and
      .message == ("The job has exceeded the maximum execution time of " + $limit);
    def step_deadline($prefix): valid and .annotation_level == "failure" and .path == ".github" and
      .blob_href == $blob and (.message | startswith($prefix) and
        (ltrimstr($prefix) | test("\\A[1-9][0-9]? minutes\\.\\z")));
    def timeout_diagnostic: .annotation_level == "failure" and
      (.message | strings | test("has timed out|maximum execution time"; "i"));
    # The runner can add this exact failure after the platform deadline.
    def runner_diagnostic: .annotation_level == "failure" and .message == "The operation was canceled.";
    select(contains("\u0000") | not) | fromjson |
    if type != "array" then "unknown"
    elif any(.[]; deadline) then
      if length < 100 and all(.[]; valid) and ([.[] | select(deadline)] | length == 1) and
        ([.[] | select(timeout_diagnostic)] | length == 1) and
        ([.[] | select(cancelled)] | length <= 1 and all(.[]; runner_diagnostic)) and
        all(.[]; .annotation_level != "failure" or deadline or runner_diagnostic)
      then "deadline" else "mixed" end
    elif length == 0 or length >= 100 or any(.[]; valid | not) then "unknown"
    elif any(.[]; timeout_diagnostic) then
      if $conclusion == "failure" and ([.[] | select(timeout_diagnostic)] | length == 1) then
        (if $export_window != "-" and any(.[]; step_deadline($export_prefix)) then ["export", $export_prefix]
         elif $upload_window != "-" and any(.[]; step_deadline($upload_prefix)) then ["upload", $upload_prefix]
         else [] end) as $step |
        if $step == [] then "unknown"
        else
          $step[1] as $prefix |
          (first(.[] | select(step_deadline($prefix))) | .message | ltrimstr($prefix) | split(" ")[0]) as $minutes |
          (if ([.[] | select(cancelled)] | length <= 1 and all(.[]; runner_diagnostic)) and
            all(.[]; .annotation_level != "failure" or step_deadline($prefix) or runner_diagnostic)
           then "deadline" else "mixed" end) as $kind |
          "\($step[0]):\($minutes):\($kind):\(length)"
        end
      else "unknown" end
    elif any(.[]; .message | test("cancel(l)?ed by (the )?(user|operator)"; "i")) then "cancelled"
    elif $conclusion == "failure" and all(.[]; cancelled | not) and
      any(.[]; .annotation_level == "failure" and ($failed_step or
        (.message | test("^Process completed with exit code [1-9][0-9]*\\.$")))) then "ordinary-failure"
    else "unknown" end') || return 2
  if [[ $result =~ ^(export|upload):([1-9][0-9]?):(deadline|mixed):([1-9][0-9]?)$ ]]; then
    phase=${BASH_REMATCH[1]} duration=${BASH_REMATCH[2]} count=${BASH_REMATCH[4]}
    window=$export_window
    if [[ $phase == upload ]]; then window=$upload_window; fi
    verify_step_budget "$phase" "$check" "$duration" "$count" "$job_id" "$job_name" "$window" || return 2
  fi
  printf '%s\n' "$result"
}

if [[ ${5:-} == --job-deadline ]]; then
  [[ $# == 7 ]] || exit 2
  case $6 in
    freshness) limit=5m0s ;;
    signer) limit=15m0s ;;
    *) exit 2 ;;
  esac
  [[ $(read_annotations "$7" "$limit" cancelled false) == deadline ]]
  exit
fi

endpoint="repos/$repo/actions/runs/$run"
if [[ ${5:-} == --job-inventory ]]; then
  inventory=$(jq -ces 'select(length == 2 and all(.[]; type == "array"))') || exit 2
  record=$(jq -c '.[0]' <<< "$inventory" | read_worker false) || exit 2
else
  record=$(gh api --paginate --slurp "$endpoint/attempts/$attempt/jobs?per_page=100" | read_worker false) || exit 2
fi
if [[ $record == retained ]]; then
  (( attempt > 1 )) || exit 2
  if [[ ${5:-} == --job-inventory ]]; then
    jq -c '.[1]' <<< "$inventory" | read_worker true || exit 2
  else
    gh api --paginate --slurp "$endpoint/jobs?filter=all&per_page=100" | read_worker true || exit 2
  fi
  exit 1
fi
IFS=$'\t' read -r id conclusion check complete mixed failed_step job_name export_window upload_window <<< "$record"
if [[ $conclusion == success || $conclusion == skipped ]]; then
  [[ $complete == true ]] || exit 2
  [[ $mixed == false ]] || exit 6
  printf '%s\n' "$id"
  exit 1
fi
evidence=$(read_annotations "$check" 30m0s "$conclusion" "$failed_step" "$id" "$job_name" "$export_window" "$upload_window") || exit 2
if [[ $evidence == export:* || $evidence == upload:* ]]; then
  IFS=: read -r phase minutes evidence _ <<< "$evidence"
  if [[ ${5:-} == --report ]]; then
    if [[ $phase == upload ]]; then printf 'upload:%s\n' "$minutes"; else printf '%s\n' "$minutes"; fi
  fi
fi
case "$evidence" in
  deadline)
    [[ $complete == true && $mixed == false ]] || exit 3
    if [[ ${5:-} != --report ]]; then printf '%s\n' "$id"; fi
    exit 0 ;;
  mixed) exit 3 ;;
  cancelled) [[ $complete == true ]] && exit 5; exit 2 ;;
  ordinary-failure) [[ $complete == true && $mixed == false ]] || exit 2; printf '%s\n' "$id"; exit 4 ;;
  *) exit 2 ;;
esac
