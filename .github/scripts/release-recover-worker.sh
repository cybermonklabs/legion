#!/usr/bin/env bash
set -euo pipefail

refuse() {
  printf 'Refusing worker recovery. %s\n' "$1" >&2
  exit 1
}

number='(0|[1-9][0-9]*)'
if [[ $# -lt 2 || $# -gt 3 || ! $1 =~ ^[1-9][0-9]*$ ||
      ! $2 =~ ^legion-v$number\.$number\.$number$ || ( $# -eq 3 && $3 != --confirmed-timeout ) ]]; then
  echo 'Usage: bash .github/scripts/release-recover-worker.sh RUN_ID LEGION_TAG [--confirmed-timeout]' >&2
  exit 2
fi
run_id=$1
tag=$2
confirmation=${3:-}
script_dir=$(dirname -- "${BASH_SOURCE[0]}")
source "$script_dir/release-job-inventory.sh"
repo=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
[[ $repo =~ ^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$ ]] || refuse 'Could not identify the repository.'
run_endpoint="repos/$repo/actions/runs/$run_id"
selected_run() {
  jq -ser --arg repo "$repo" --argjson id "$run_id" '
    select(length == 1) | .[0] |
    select(.id == $id and .repository.full_name == $repo and .head_repository.full_name == $repo and
      .path == ".github/workflows/release.yaml" and .event == "push" and .head_branch == "main" and
      .status == "completed" and (.conclusion | IN("failure", "cancelled", "timed_out")) and
      (.head_sha | type == "string" and test("^[0-9a-f]{40}$")) and
      (.run_attempt | type == "number" and . > 0 and floor == .)) |
    [.head_sha, .run_attempt, .conclusion] | @tsv'
}
fields=$(gh api "$run_endpoint" | selected_run) || refuse 'Select a completed failed or timed-out main push release.'
IFS=$'\t' read -r source attempt conclusion <<< "$fields"
git cat-file -e "$source:.github/scripts/release-worker-timeout.sh" 2>/dev/null ||
  refuse 'The run predates guarded worker recovery.'
signer_source=$(git show "$source:.github/workflows/worker-image.yaml") ||
  refuse 'Could not read the original worker publication workflow.'
if grep -Fxq '  publish_worker:' <<< "$signer_source"; then
  signer_name='publish / publish_worker'
elif grep -Fxq '  publish:' <<< "$signer_source"; then
  signer_name='publish / publish'
else
  refuse 'The original workflow has no recognized worker signer.'
fi
targets=$(git show "$source:.github/go-release-targets.json") ||
  refuse 'Could not read the original Legion archive targets.'
inventory=$(release_job_inventory "$repo" "$run_id" "$attempt" "$source") ||
  refuse 'The attempt and history do not agree on a complete job inventory.'
jobs=$(jq -ce --argjson attempt "$attempt" --argjson targets "$targets" --arg signer "$signer_name" '
  def execution: [.started_at, .completed_at, .runner_id, .steps];
  def proof_failure:
    .name == "Report a worker failure after independent publication" and .conclusion == "failure";
  [$targets.legion[] | select(type == "string" and test("^[a-z0-9]+/[a-z0-9]+$")) |
    "legion_build (" + . + ")"] as $archives |
  select(($archives | length) > 0 and ($archives | length) == ($targets.legion | length) and
    ($archives | length) == ($archives | unique | length)) |
  (.history | group_by(.name) | map(max_by(.run_attempt))) as $latest |
  [.history[] | select(.name == "plan_and_reserve / reserve_releases")] as $reservations |
  ($reservations | max_by(.run_attempt) | select(.conclusion == "success") | execution) as $selected_execution |
  ($reservations | map(select(.conclusion == "success" and execution == $selected_execution)) |
    min_by(.run_attempt) | {id, run_attempt, steps}) as $reservation |
  select(all($archives[]; . as $name |
    any($latest[]; .name == $name and (.conclusion | IN("success", "failure"))))) |
  all($archives[]; . as $name | any($latest[]; .name == $name and .conclusion == "success")) as $archives_ready |
  ($latest[] | select(.name == "worker_image")) as $worker |
  select($worker.conclusion | IN("success", "failure", "cancelled", "timed_out")) |
  {worker: $worker, reservation: $reservation, archives_ready: $archives_ready, archive: [
    $latest[] | select(.run_attempt == $attempt and .conclusion == "failure" and
      (.name as $name | $archives | index($name) != null)) | .id
  ][0], signer: (
    if $archives_ready
    then [$latest[] | select(.name == $signer and .run_attempt == $attempt) |
      {id, conclusion, check_run_url, proof_failed: any(.steps[]?; proof_failure)}][0]
    else null end
  ), package_proof_failed: (
    $signer == "publish / publish_worker" and any($latest[];
      .name == "publish / publish" and .run_attempt == $attempt and .conclusion == "failure" and
      any(.steps[]?; .status == "completed" and proof_failure))
  ), freshness: [$latest[] | select(.name == "publish / freshness" and .run_attempt == $attempt) |
    {id, conclusion, check_run_url}][0]}' \
  <<< "$inventory") || refuse 'The job history does not establish a successful reservation and eligible release builds.'
worker_inventory=$inventory
deadline_stage=''
if expired=$(jq -er '
  def expired: .conclusion | IN("cancelled", "timed_out");
  select(.worker.conclusion == "success" and .archives_ready) |
  [if (.freshness | expired) and (.signer == null or (.signer.conclusion | IN("failure", "skipped"))) then
     ["freshness", .freshness.id, (.freshness.check_run_url // "-")]
   elif .signer != null and (.signer | expired) then ["signer", .signer.id, (.signer.check_run_url // "-")]
   else empty end] | .[] | @tsv' <<< "$jobs"); then
  IFS=$'\t' read -r deadline_stage expired_job expired_check <<< "$expired"
  if [[ $conclusion == cancelled && $confirmation != --confirmed-timeout ]]; then
    refuse 'Confirm the platform deadline and confirm the run was never deliberately cancelled.'
  fi
  bash "$script_dir/release-worker-timeout.sh" "$repo" "$run_id" "$attempt" "$source" \
    --job-deadline "$deadline_stage" "$expired_check" ||
    refuse 'GitHub did not establish an exact, unambiguous job deadline.'
  # Exclude only the verified expiry when checking for mixed cancellation.
  worker_inventory=$(jq -ce --argjson id "$expired_job" \
    '(.current, .history) |= map(select(.id != $id))' <<< "$inventory")
fi
status=0
worker_id=$(release_inventory_worker "$repo" "$run_id" "$attempt" "$source" <<< "$worker_inventory") || status=$?
resume_signer=false
case $status in
  0)
    [[ $confirmation == --confirmed-timeout ]] ||
      refuse 'Confirm the platform worker timeout in Actions before recovering this run.'
    job_id=$(jq -er --argjson attempt "$attempt" --argjson id "$worker_id" \
      '.worker | select(.run_attempt == $attempt and .id == $id and .conclusion != "success") | .id' <<< "$jobs") ||
      refuse 'The latest attempt does not identify that worker job.'
    ;;
  1)
    if [[ -n $deadline_stage ]]; then
      [[ $(jq -r '.worker.id' <<< "$jobs") == "$worker_id" ]] ||
        refuse 'Cannot corroborate the successful worker for the expired job.'
      resume_signer=true
      job_id=$expired_job
    else
      [[ $conclusion == failure && -z $confirmation ]] ||
        refuse 'This attempt does not establish a platform worker deadline.'
      job_id=$(jq -er --argjson id "$worker_id" '
        select(.worker.id == $id and .worker.conclusion == "success") |
        if .archive != null then ["archive", .archive]
        elif .signer.conclusion == "failure" then ["signer", .signer.id]
        elif .archives_ready and .package_proof_failed and (.signer == null or .signer.conclusion == "skipped") and
          (.freshness.conclusion | IN("success", "failure")) then ["freshness", .freshness.id]
        else empty end | @tsv' <<< "$jobs") ||
        refuse 'The current attempt has no eligible failed archive, signer or freshness job after a successful worker.'
      IFS=$'\t' read -r stage job_id <<< "$job_id"
      if [[ $stage == signer || $stage == freshness ]]; then resume_signer=true; fi
    fi
    ;;
  4)
    [[ $conclusion == failure && -z $confirmation ]] ||
      refuse 'An ordinary worker failure needs a failed workflow and no timeout confirmation.'
    job_id=$(jq -er --argjson attempt "$attempt" --argjson id "$worker_id" \
      '.worker | select(.run_attempt == $attempt and .id == $id and .conclusion == "failure") | .id' <<< "$jobs") ||
      refuse 'The latest attempt does not identify that failed worker job.'
    ;;
  5) refuse 'The worker job was deliberately cancelled.' ;;
  *) refuse 'GitHub did not establish unambiguous worker evidence. Check for any deliberate run cancellation.' ;;
esac

reservation_attempt=$(jq -er .reservation.run_attempt <<< "$jobs")
receipt_dir=$(mktemp -d)
trap 'rm -rf -- "$receipt_dir"' EXIT
recovery_guide='docs/kubernetes/worker-image.md#release-run-recovery'
choose_run="See $recovery_guide to choose the release run for a fresh plan."
fresh_plan="Could not establish the original worker reservation receipt. $choose_run"
reservation_job=$(jq -er '
  def step($name): [.reservation.steps[]? | select(.name == $name)] |
    select(length == 1) | .[0] | select(.status == "completed" and .conclusion == "success");
  def clock: type == "string" and test("\\A[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z\\z");
  step("Describe the original worker reservation for recovery") as $receipt |
  step("Keep the worker reservation receipt for exact-job recovery") as $upload |
  select(($receipt.number | type == "number") and $upload.number == ($receipt.number + 1) and
    ($upload.started_at | clock) and ($upload.completed_at | clock) and $upload.started_at <= $upload.completed_at) |
  [.reservation.id, $upload.started_at, $upload.completed_at] | @tsv
' <<< "$jobs") || refuse "$fresh_plan"
IFS=$'\t' read -r reservation_job_id upload_start upload_end <<< "$reservation_job"
receipt_name="worker-reservation-$run_id-$reservation_attempt"
reservation_artifact=$(gh api "repos/$repo/actions/jobs/$reservation_job_id/logs" |
  awk -v prefix="Artifact worker-reservation-$run_id-" -v expected="Artifact $receipt_name" \
    -v start="$upload_start" -v end="$upload_end" '
    {
      text = substr($0, length($1) + 2)
      clock = substr($1, 1, 19) "Z"
      if (index(text, prefix) != 1 || text !~ / has been successfully uploaded! /) next
      uploads++
      if ($1 ~ /^[0-9:T.-]+Z$/ && clock >= start && clock <= end &&
          text ~ ("^" expected " has been successfully uploaded! Final size is [1-9][0-9]* bytes[.] Artifact ID is [1-9][0-9]*$")) id = $NF
    }
    END { if (uploads == 1 && id != "") print id; else exit 1 }'
) || refuse "$fresh_plan"
reservation_artifact_digest() {
  gh api --paginate --slurp "$run_endpoint/artifacts?per_page=100" |
    jq -er --arg name "$receipt_name" --argjson artifact "$reservation_artifact" --argjson run "$run_id" --arg sha "$source" '
      select(type == "array" and length > 0 and all(.[]; (.artifacts | type == "array"))) |
      [.[].artifacts[]] as $items |
      select(all(.[]; .total_count == ($items | length))) |
      [$items[] | select(.name == $name)] | select(length == 1) | .[0] |
      select(.id == $artifact and .name == $name and .expired == false and
        .workflow_run.id == $run and .workflow_run.head_sha == $sha and .workflow_run.head_branch == "main") |
      .digest | strings | select(test("\\Asha256:[0-9a-f]{64}\\z"))
    '
}
reservation_digest=$(reservation_artifact_digest) || refuse "$fresh_plan"
receipt_archive=$receipt_dir/reservation.zip
gh api "repos/$repo/actions/artifacts/$reservation_artifact/zip" > "$receipt_archive" || refuse "$fresh_plan"
archive_sum=$(sha256sum < "$receipt_archive") || refuse "$fresh_plan"
[[ sha256:${archive_sum%% *} == "$reservation_digest" ]] || refuse "$fresh_plan"
members=$(unzip -Z1 "$receipt_archive") || refuse "$fresh_plan"
[[ $members == worker-reservation.json ]] || refuse "$fresh_plan"
receipt=$receipt_dir/worker-reservation.json
unzip -p "$receipt_archive" worker-reservation.json | dd bs=4097 count=1 iflag=fullblock status=none > "$receipt" ||
  refuse "$fresh_plan"
[[ -f $receipt && ! -L $receipt && $(wc -c < "$receipt") -le 4096 ]] || refuse "$fresh_plan"
receipt_fields=$(jq -ser --arg source "$source" --arg tag "$tag" --argjson run "$run_id" --argjson attempt "$reservation_attempt" '
  select(length == 1) | .[0] |
  select(.schema == "legion-worker-reservation/v1" and .run_id == $run and .attempt == $attempt and
    .source == $source and .tag == $tag and
    (.tag_object | strings | test("\\A[0-9a-f]{40}\\z")) and
    (.previous | strings | test("\\A(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\z")) and
    ((.notice_baseline == "initial" and .previous == "0.0.0") or
      (.notice_baseline | strings | test("\\A[0-9a-f]{40}\\z")))) |
  [.tag_object, .previous, .notice_baseline] | @tsv
' "$receipt") || refuse "$fresh_plan"
IFS=$'\t' read -r tag_object previous notice_baseline <<< "$receipt_fields"
worker_key=
original_release=
verify_unpublished_release() {
  local release receipt_hash=
  release=$(GITHUB_REPOSITORY="$repo" bash "$script_dir/release-current-source.sh" --legion-release-state "$tag" --draft-id) ||
    refuse 'Could not prove a stable Legion release boundary.'
  case $release in
    missing) ;;
    draft:*)
      $resume_signer || refuse 'Only the signer can complete an original Legion draft.'
      receipt_hash=$(GITHUB_REPOSITORY="$repo" bash "$script_dir/release-worker-draft.sh" verify "$tag" \
        "${release#draft:}" "$run_id" "$attempt" "$source" "$tag_object" "$reservation_attempt" "$previous" "$notice_baseline") ||
        refuse 'Could not verify the original attested Legion draft.'
      [[ $receipt_hash =~ ^[0-9a-f]{64}$ ]] || refuse 'The original draft receipt digest is invalid.' ;;
    public) refuse "The Legion release already exists. A distribution retry needs the original run at the current main tip. See $recovery_guide for distribution retry and exact worker version-tag repair." ;;
    *) refuse 'GitHub returned an unknown Legion release boundary.' ;;
  esac
  if [[ -z $original_release ]]; then
    original_release="$release:$receipt_hash"
  elif [[ $original_release != "$release:$receipt_hash" ]]; then
    refuse 'The original Legion release boundary changed before the retry.'
  fi
}

verify_release_boundary() {
  local current
  local -a options=(--tag "$tag" --tag-object "$tag_object")
  if [ -n "$worker_key" ]; then
    options+=(--worker-release-key "$worker_key" --worker-notice-baseline "$previous" "$notice_baseline")
  fi
  verify_unpublished_release
  current=$(GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_SHA="$source" GITHUB_REPOSITORY="$repo" \
    bash "$script_dir/release-current-source.sh" legion-v "${options[@]}") ||
    refuse "Could not verify the original reservation and notice proof. $choose_run"
  [[ $current == current=true ]] ||
    refuse "A public release superseded the reservation or its notice baseline. $choose_run"
}
verify_release_boundary
main=$(git rev-parse --verify 'FETCH_HEAD^{commit}')
if [[ $main != "$source" ]]; then
  original_proof=$(git show "$source:.github/scripts/release-worker-notices.sh") ||
    refuse 'The pinned signer cannot compare worker notices after main advances.'
  grep -Fxq '  compare-history)' <<< "$original_proof" ||
    refuse 'The pinned signer cannot compare worker notices after main advances.'
fi
command -v worker-release >/dev/null ||
  refuse 'Build the worker-release command from main and put it on PATH.'
proof=$(env -u GH_TOKEN -u GITHUB_TOKEN WORKER_SETUP=success \
  bash "$script_dir/release-worker-notices.sh" proof "$source" --release-key) ||
  refuse 'Could not prove worker source freshness.'
[[ ${proof%%$'\n'*} == "tip=$main" ]] || refuse "Main no longer has the same worker and release inputs. $choose_run"
[[ ${proof#*$'\n'} =~ ^worker_release_key=([0-9a-f]{40})$ ]] ||
  refuse "Could not establish the worker release key. $choose_run"
worker_key=${BASH_REMATCH[1]}
if $resume_signer && [[ $deadline_stage != freshness ]]; then
  freshness=$(jq -r '.freshness.conclusion // ""' <<< "$jobs")
  [[ $freshness != cancelled ]] || refuse 'The freshness job was cancelled without a verified timeout.'
  if [[ $main != "$source" || $freshness == failure ]] ||
    jq -e '.signer.proof_failed' <<< "$jobs" >/dev/null; then
    job_id=$(jq -er '.freshness | select(.conclusion | IN("success", "failure")) | .id' <<< "$jobs") ||
      refuse 'The signer needs a new proof, but this attempt has no eligible freshness job.'
  fi
fi
final_inventory=$(release_job_inventory "$repo" "$run_id" "$attempt" "$source") ||
  refuse 'The final attempt and history do not agree on a complete job inventory.'
[[ $final_inventory == "$inventory" ]] || refuse 'The job inventory changed during recovery admission.'
verify_release_boundary
[[ $(CHECKED_TIP=$main bash "$script_dir/release-worker-tip.sh") == true ]] ||
  refuse 'Main advanced during recovery admission.'
if [[ -n $deadline_stage ]]; then
  bash "$script_dir/release-worker-timeout.sh" "$repo" "$run_id" "$attempt" "$source" \
    --job-deadline "$deadline_stage" "$expired_check" ||
    refuse 'The final job annotations did not establish an unambiguous deadline.'
fi
# The equality check also covers the input from which the verified deadline job was excluded.
final_status=0
final_worker=$(release_inventory_worker "$repo" "$run_id" "$attempt" "$source" <<< "$worker_inventory") || final_status=$?
[[ $final_status == "$status" && $final_worker == "$worker_id" ]] ||
  refuse 'The worker job identity or failure classification changed during recovery admission.'
# Refuse an attempt that was replaced while checking the reservation.
[[ $(gh api "$run_endpoint" | selected_run) == "$fields" ]] || refuse 'The workflow attempt changed.'
[[ $(reservation_artifact_digest) == "$reservation_digest" ]] ||
  refuse 'The original worker reservation artifact changed before recovery.'
# Request one immutable job ID so a replacement attempt cannot broaden the rerun.
gh run rerun "$run_id" --job "$job_id"
