#!/usr/bin/env bash
release_inventory_json() {
  jq -Rsec 'select(contains("\u0000") | not) | fromjson'
}

# Read and compare both GitHub job inventories before selecting a job.
release_job_inventory() {
  local repo=$1 run=$2 attempt=$3 sha=$4 endpoint current history
  endpoint="repos/$repo/actions/runs/$run"
  current=$(gh api --paginate --slurp "$endpoint/attempts/$attempt/jobs?per_page=100" | release_inventory_json) || return
  history=$(gh api --paginate --slurp "$endpoint/jobs?filter=all&per_page=100" | release_inventory_json) || return
  jq -cesS --argjson run "$run" --argjson attempt "$attempt" --arg sha "$sha" '
    def id: type == "number" and . > 0 and . <= 9007199254740991 and . == floor;
    def clock: . == null or (type == "string" and length > 0);
    def jobs:
      select(type == "array" and length > 0 and all(.[]; (.jobs | type == "array"))) |
      [.[].jobs[]] as $rows |
      select(($rows | length) > 0 and all(.[]; .total_count == ($rows | length)) and
        ($rows | length) == ($rows | map(.id) | unique | length) and
        ($rows | length) == ($rows | map([.run_attempt, .name]) | unique | length) and
        all($rows[]; (.id | id) and .run_id == $run and .head_sha == $sha and .status == "completed" and
          (.run_attempt | id and . <= $attempt) and
          (.name | type == "string" and length > 0 and (test("[\\x00-\\x1f\\x7f]") | not)) and
          has("started_at") and has("completed_at") and (.started_at | clock) and (.completed_at | clock) and
          (.conclusion | IN("success", "skipped", "neutral", "failure", "cancelled", "timed_out",
            "action_required", "stale", "startup_failure")))) |
      $rows | map({id, name, run_id, run_attempt, head_sha, status, conclusion,
        started_at, completed_at, runner_id, check_run_url, steps}) | sort_by(.id);
    select(length == 2) | (.[0] | jobs) as $current | (.[1] | jobs) as $history |
    select($current == [$history[] | select(.run_attempt == $attempt)]) |
    {current: $current, history: $history}
  ' <<< "$current"$'\n'"$history"
}

release_inventory_worker() {
  local pages
  pages=$(jq -ce '.current, .history | [{jobs: ., total_count: length}]') || return 2
  bash "$(dirname -- "${BASH_SOURCE[0]}")/release-worker-timeout.sh" "$@" --job-inventory <<< "$pages"
}
