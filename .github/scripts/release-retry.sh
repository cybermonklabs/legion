#!/usr/bin/env bash
set -euo pipefail

if [[ $# -lt 1 || $# -gt 2 || ! $1 =~ ^[1-9][0-9]*$ ||
      ( $# -eq 2 && ! $2 =~ ^[1-9][0-9]*$ ) ]]; then
  echo 'Usage: bash .github/scripts/release-retry.sh RUN_ID [JOB_ID]' >&2
  exit 2
fi
refuse() {
  printf 'Refusing the retry. %s\n' "$1" >&2
  exit 1
}

run_id=$1
job_id=${2:-}
script_dir=$(dirname -- "${BASH_SOURCE[0]}")
source "$script_dir/release-job-inventory.sh"
endpoint="repos/{owner}/{repo}/actions/runs/$run_id"
main_tip() {
  gh api 'repos/{owner}/{repo}/commits/main' --jq .sha |
    jq -Rser 'select(test("\\A[0-9a-f]{40}\\n\\z")) | rtrimstr("\n")'
}
main=$(main_tip) || refuse 'Could not read the exact main tip.'
selected_run() {
  release_inventory_json | jq -er --arg main "$main" --argjson id "$run_id" '
    select(.id == $id and .id <= 9007199254740991 and .path == ".github/workflows/release.yaml" and .event == "push" and
      .head_branch == "main" and .head_sha == $main and .status == "completed" and
      .conclusion == "failure" and .head_repository.full_name == .repository.full_name and
      (.repository.full_name | test("^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")) and
      (.run_attempt | type == "number" and . > 0 and . <= 9007199254740991 and . == floor)) |
    [.repository.full_name, .run_attempt] | @tsv'
}

if ! selected=$(gh api "$endpoint" | selected_run) ||
   ! git cat-file -e "$main:.github/scripts/release-worker-timeout.sh" 2>/dev/null; then
  refuse 'The retry requires a failed push release at the current main tip and a local copy of that commit with the retry guard. See docs/kubernetes/worker-image.md#release-run-recovery.'
fi
IFS=$'\t' read -r repo attempt <<< "$selected"
inventory=$(release_job_inventory "$repo" "$run_id" "$attempt" "$main") ||
  refuse 'The attempt and history do not agree on a complete job inventory.'
current=$(jq -ce --argjson attempt "$attempt" '
  select(all(.history | group_by(.name)[] | max_by(.run_attempt);
    .run_attempt == $attempt or (.conclusion | IN("success", "skipped", "neutral")))) | .current
' <<< "$inventory") || refuse 'A missing current job did not finish successfully in an earlier attempt.'
status=0
worker_id=$(release_inventory_worker "$repo" "$run_id" "$attempt" "$main" <<< "$inventory") || status=$?
case $status in
  1|4) ;;
  0) refuse 'Confirm the worker deadline and use release-recover-worker.sh.' ;;
  *) refuse 'The attempt has cancelled jobs or unverified worker evidence.' ;;
esac
failed=$(jq -ce '
  select(all(.[]; .conclusion | IN("success", "skipped", "neutral", "failure"))) |
  map(select(.conclusion == "failure") | {id, name}) | select(length > 0)
' <<< "$current") || refuse 'The attempt has no verified ordinary failed jobs.'
worker_release() {
  local record object tag state
  record=$(git --no-replace-objects ls-remote --tags origin 'refs/tags/legion-v*' |
    bash "$script_dir/release-current-source.sh" --tag-family-records refs/tags/legion-v |
    jq -er --arg main "$main" '
      def legion_version: test("\\Arefs/tags/legion-v(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\z");
      [to_entries[] | select(.value[1] == $main and (.key | legion_version))] |
      select(length <= 1) |
      if length == 0 then "" else .[0] | [(.key | ltrimstr("refs/tags/")), .value[0]] | @tsv end
    ') || return 1
  if [[ -z $record ]]; then
    [[ $job_name == "publish / "* ]] || return 1
    return 0
  fi
  IFS=$'\t' read -r tag object <<< "$record"
  state=$(GITHUB_REPOSITORY="$repo" bash "$script_dir/release-current-source.sh" --legion-release-state "$tag") || return 1
  printf '%s %s %s\n' "$tag" "$object" "$state"
}
check_worker_release=false
release_before=''
if [ -n "$job_id" ]; then
  job_name=$(jq -er --arg id "$job_id" '.[] | select((.id | tostring) == $id) | .name' <<< "$failed") ||
    refuse 'That job is not a failed job of the current attempt. List the current failures again.'
  case $job_name in
    worker_image | 'worker_image / build' | 'legion_build ('*')' | 'publish / freshness' | 'publish / publish' | 'publish / publish_worker')
      check_worker_release=true
      release_before=$(worker_release) || refuse 'Could not prove a stable Legion release boundary for this job.' ;;
  esac
  final_inventory=$(release_job_inventory "$repo" "$run_id" "$attempt" "$main") ||
    refuse 'The final attempt and history do not agree on a complete job inventory.'
  [[ $final_inventory == "$inventory" ]] || refuse 'The job inventory changed during retry admission.'
  final_status=0
  final_worker=$(release_inventory_worker "$repo" "$run_id" "$attempt" "$main" <<< "$final_inventory") || final_status=$?
  [[ $final_status == "$status" && $final_worker == "$worker_id" ]] ||
    refuse 'The worker job identity or failure classification changed during retry admission.'
  if $check_worker_release; then
    final_release=$(worker_release) || refuse 'Could not recheck the exact Legion release state.'
    [[ $final_release == "$release_before" ]] ||
      refuse 'The exact Legion reservation or release state changed during retry admission.'
  fi
fi
if ! final_selected=$(gh api "$endpoint" | selected_run) || [[ $final_selected != "$selected" ]] ||
   ! final_main=$(main_tip) || [[ $final_main != "$main" ]]; then
  refuse 'The attempt or main changed.'
fi
if [ -z "$job_id" ]; then
  printf 'Failed jobs in attempt %s (job ID and name):\n' "$attempt"
  jq -r '.[] | [.id, .name] | @tsv' <<< "$failed"
  printf 'To retry one, run bash .github/scripts/release-retry.sh %s JOB_ID\n' "$run_id"
  exit 0
fi
# GitHub rejects a job ID from a superseded attempt, even if its replacement has finished.
gh api --method POST "repos/$repo/actions/jobs/$job_id/rerun"
printf 'Requested job %s from attempt %s. List failures again after the attempt completes.\n' "$job_id" "$attempt"
