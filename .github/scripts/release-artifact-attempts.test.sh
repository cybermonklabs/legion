#!/usr/bin/env bash
set -euo pipefail
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
flows=$scripts/../workflows
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/artifacts"
release=$(yq -o=json 'explode(.)' "$flows/release.yaml")
planner=$(yq -o=json 'explode(.)' "$flows/dispatch-grant-backfill.yaml")
signer=$(yq -o=json 'explode(.)' "$flows/worker-image.yaml")

render() {
  jq -cn --argjson fields "$1" --argjson context "$2" '{job:$fields, context:$context}' |
    bun --no-install "$scripts/worker-bindings.mjs" --project-env
}
producer_context() { jq -cn --arg attempt "$1" '{github:{run_attempt:$attempt,event_name:"push"}}'; }
upload() {
  local job=$1 path=$2 attempt=$3 bytes=$4 document=$5 fields rendered name
  fields=$(jq -cer --arg job "$job" --arg path "$path" '
    [.jobs[$job].steps[] | select(.uses? | strings | startswith("actions/upload-artifact@")) |
     select(.with.path | endswith($path)) | .with | {name,overwrite:(.overwrite // "false")}]
    | select(length == 1) | .[0]' <<< "$document")
  rendered=$(render "$fields" "$(producer_context "$attempt")")
  name=$(jq -er '.name | select(test("^[a-z0-9-]+$"))' <<< "$rendered")
  printf 'Upload %s from attempt %s as %s\n' "$path" "$attempt" "$name"
  [[ $(jq -r .overwrite <<< "$rendered") == false ]]
  (set -o noclobber; printf '%s\n' "$bytes" > "$work/artifacts/$name")
  printf '%s\n' "$name" > "$work/last-upload"
}
producer_attempt() {
  local job=$1 attempt=$2 document=$3 fields
  fields=$(jq -c --arg job "$job" '{attempt:(.jobs[$job].outputs.artifact_attempt // "")}' <<< "$document")
  render "$fields" "$(producer_context "$attempt")" | jq -er .attempt
}
read_artifact() {
  local step=$1 context=$2 fields name
  fields=$(jq -cer --arg step "$step" '.jobs.publish.steps[] | select(.id == $step) | .with | {name}' <<< "$signer")
  name=$(render "$fields" "$context" | jq -er '.name | select(test("^[a-z0-9-]+$"))')
  printf 'Read %s via %s\n' "$step" "$name" >&2
  cat "$work/artifacts/$name"
}

signer_context() {
  jq -cn --arg job "$1" --arg attempt "$2" '
    {github:{run_attempt:"3",event_name:"push"},inputs:{builds:({
      ($job):{outputs:{artifact_attempt:$attempt}}
    } | tojson)}}'
}

case ${1:?artifact control} in
  notes)
    # Attempt one terminates after uploading notes but before uploading the reservation receipt.
    notes_path=/release-notes/legion/release-notes.md
    upload plan_releases "$notes_path" 1 original-notes "$planner"
    old_notes=$(<"$work/last-upload")
    [[ ! -e $work/artifacts/worker-reservation-23-1 ]]
    upload plan_releases "$notes_path" 2 fresh-notes "$planner"
    [[ $(<"$work/last-upload") != "$old_notes" && $(<"$work/artifacts/$old_notes") == original-notes ]]
    fresh_notes=$(<"$work/last-upload")
    producer="$work/release-notes/legion/release-notes.md"
    mkdir -p "${producer%/*}"
    cp "$work/artifacts/$fresh_notes" "$producer"
    payload=$(jq -er '.jobs.plan_releases.steps[] | select(.id == "legion_notes_payload") | .run' <<< "$planner")
    HAS_NOTES=true RUNNER_TEMP=$work GITHUB_OUTPUT="$work/notes-output" bash -eo pipefail -c "$payload"
    digest=$(sed -n 's/^digest=//p' "$work/notes-output")
    job_fields=$(jq -cer '.jobs.plan_releases.outputs | {legion_notes_id,legion_notes_digest}' <<< "$planner")
    job_context=$(jq -cn --arg digest "$digest" '{steps:{
      upload_legion_notes:{outputs:{"artifact-id":"92"}},
      legion_notes_payload:{outputs:{digest:$digest}}}}')
    produced=$(render "$job_fields" "$job_context")
    workflow_fields=$(jq -cer '.on.workflow_call.outputs | {legion_notes_id,legion_notes_digest} | map_values(.value)' <<< "$planner")
    workflow_context=$(jq -cn --argjson output "$produced" '{jobs:{plan_releases:{outputs:$output}}}')
    carried=$(render "$workflow_fields" "$workflow_context")
    context=$(jq -cn --argjson output "$carried" '{github:{run_attempt:"3"},inputs:{builds:({
      plan_and_reserve:{outputs:($output + {artifact_attempt:"2"})}
    } | tojson)}}')
    download=$(jq -cer '.jobs.publish_worker.steps[] | select(.id == "download_legion_notes") | .with |
      select(.["digest-mismatch"] == "error" and .name == null) | {id:.["artifact-ids"]}' <<< "$signer")
    id=$(render "$download" "$context" | jq -er .id)
    cp "$work/artifacts/$old_notes" "$work/artifacts/91"
    cp "$work/artifacts/$fresh_notes" "$work/artifacts/92"
    [[ $id == 92 && $(<"$work/artifacts/$id") == fresh-notes && $(<"$work/artifacts/91") == original-notes ]]
    observed=$(sha256sum < "$work/artifacts/$id")
    [[ $(jq -er .legion_notes_digest <<< "$carried") == "${observed%% *}" ]] ;;
  packages)
    # The two tarballs can come from independent attempts.
    upload claude_envoy_build packages/claude-envoy/'*.tgz' 1 original-claude "$release"
    old_claude=$(<"$work/last-upload")
    upload claude_envoy_build packages/claude-envoy/'*.tgz' 2 fresh-claude "$release"
    upload codex_envoy_build /codex-envoy-tarball/'*.tgz' 1 fresh-codex "$release"
    [[ $(<"$work/artifacts/$old_claude") == original-claude ]]
    attempt=$(producer_attempt claude_envoy_build 2 "$release")
    context=$(signer_context claude_envoy_build "$attempt")
    [[ $(read_artifact claude_package "$context") == fresh-claude ]]
    attempt=$(producer_attempt codex_envoy_build 1 "$release")
    context=$(signer_context codex_envoy_build "$attempt")
    [[ $(read_artifact codex_package "$context") == fresh-codex ]] ;;
  archive)
    mkdir -p "$work/build/.github/scripts" "$work/build/assets"
    printf '#!/bin/bash\n[[ $* == "build linux/amd64" ]]\nprintf "attempt %%s\\n" "$GITHUB_RUN_ATTEMPT" > assets/legion-linux-amd64.tar.gz\n' \
      > "$work/build/.github/scripts/release-build-legion.sh"
    chmod +x "$work/build/.github/scripts/release-build-legion.sh"
    archive_step=$(jq -er '.jobs.legion_build.steps[] | select(.id == "archive") | .run' <<< "$release")
    archive_name() (
      cd "$work/build"
      : > "$work/archive-output"
      TARGET=linux/amd64 ARCHIVE_KEY="$1" GITHUB_RUN_ATTEMPT="$2" RUNNER_TEMP="$work/artifacts" \
        GITHUB_OUTPUT="$work/archive-output" bash -eo pipefail -c "$archive_step"
      sed -n 's/^name=//p' "$work/archive-output"
    )
    key=$(printf '%064d' 1)
    original=$(archive_name "$key" 1)
    retried=$(archive_name "$key" 2)
    [[ $original == "legion-assets-$key-1-linux-amd64.tar.gz" ]]
    [[ $retried == "legion-assets-$key-2-linux-amd64.tar.gz" ]]
    [[ $(<"$work/artifacts/$original") == "attempt 1" && $(<"$work/artifacts/$retried") == "attempt 2" ]]
    [[ $(archive_name "$(printf '%064d' 2)" 2) != "$retried" ]]
    jq -e '.jobs.legion_build.steps[] | select(.id == "upload_archive") |
      .with.archive == false and .with.path == "${{ runner.temp }}/${{ steps.archive.outputs.name }}" and
      (.with | has("overwrite") | not)
    ' <<< "$release" >/dev/null ;;
  *) exit 2 ;;
esac
