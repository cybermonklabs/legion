#!/usr/bin/env bash
set -euo pipefail
scripts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
mode=${1:?draft operation}
tag=${2:?Legion release tag}
shift 2
repo=${GITHUB_REPOSITORY:?repository}
semver='(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)'
id_pattern='^[1-9][0-9]{0,14}$'
[[ $repo =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ && $tag =~ ^legion-v$semver$ ]]
if [[ $mode == guard-unpublished ]]; then
  [[ $# == 0 && ${WORKER_TAG_OBJECT:-} =~ ^[0-9a-f]{40}$ ]]
  test "$("$scripts/release-current-source.sh" --legion-release-state "$tag")" = missing
  tag_object=$("$scripts/release-registry-image.sh" --worker-reservation "${tag#legion-v}")
  test "$tag_object" = "$WORKER_TAG_OBJECT"
  test "$("$scripts/release-worker-tip.sh")" = true
  exit 0
fi
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
endpoint="repos/$repo/releases"
image="ghcr.io/$repo-worker"

refuse() { printf 'Release %s: %s\n' "$tag" "$1" >&2; exit 1; }
sha256() { local sum; sum=$(sha256sum < "$1"); printf '%s\n' "${sum%% *}"; }

release_state() { "$scripts/release-current-source.sh" --legion-release-state "$tag" --draft-id; }
read_draft() {
  [[ $id =~ $id_pattern && $(release_state) == "draft:$id" ]] || refuse 'The exact draft is no longer visible.'
  gh api "$endpoint/$id" > "$work/draft.json"
  jq -e --argjson id "$id" --arg tag "$tag" --arg url "https://uploads.github.com/$endpoint/$id/assets{?name,label}" '
    .id == $id and .tag_name == $tag and .name == $tag and .draft == true and .prerelease == false and
    .published_at == null and .upload_url == $url and (.body | type == "string") and (.assets | type == "array")
  ' "$work/draft.json" >/dev/null || refuse 'GitHub did not return the expected draft identity.'
}

validate_assets() {
  local complete=$1
  jq -e --slurpfile receipt "$work/receipt.json" --argjson complete "$complete" '
    $receipt[0].assets as $expected | .assets as $uploaded |
    ($uploaded | map(.name) | unique | length) == ($uploaded | length) and
    all($uploaded[]; . as $asset | .state == "uploaded" and
      any($expected[]; .name == $asset.name and .size == $asset.size and .digest == $asset.digest)) and
    ($complete | not or ($uploaded | length) == ($expected | length))
  ' "$work/draft.json" >/dev/null || refuse 'The draft has unexpected, changed, or incomplete assets.'
}

read_receipt() {
  read_draft
  jq -e '.body | capture("\\A(?<notes>[\\s\\S]*)\\n<!-- legion-worker-draft (?<receipt>[A-Za-z0-9+/=]+) -->\\n\\z")' \
    "$work/draft.json" > "$work/body.json" || refuse 'The draft has no original publication receipt.'
  jq -erj .receipt "$work/body.json" | base64 --decode > "$work/receipt.json"
  jq -erj .notes "$work/body.json" > "$work/notes"
  jq -es --arg repo "$repo" --arg source "$source" --arg tag "$tag" --arg object "$object" \
    --arg notes "$(sha256 "$work/notes")" --arg image "$image" --arg previous "$previous" --arg baseline "$baseline" \
    --argjson id "$id" --argjson run "$run" --argjson current "$attempt" --argjson reservation "$reservation" '
    def ordinal: type == "number" and . > 0 and . <= 9007199254740991 and . == floor;
    length == 1 and (.[0] |
      .schema == "legion-worker-draft/v1" and .repository == $repo and .release_id == $id and .run_id == $run and
      (.attempt | ordinal and . >= $reservation and . <= $current) and .reservation_attempt == $reservation and
      .source == $source and .tag == $tag and .tag_object == $object and
      .previous == $previous and .notice_baseline == $baseline and .notes_sha256 == $notes and
      .image == $image and (.worker_digest | strings | test("\\Asha256:[0-9a-f]{64}\\z")) and
      (.assets | type == "array" and length > 1 and length <= 32 and
       (map(.name) | sort == unique and contains(["SHA256SUMS"])) and
       all(.[]; (.name | strings | test("\\A(SHA256SUMS|legion-[a-z0-9]+-[a-z0-9]+\\.tar\\.gz)\\z")) and
         (.size | ordinal) and (.digest | strings | test("\\Asha256:[0-9a-f]{64}\\z")))))
  ' "$work/receipt.json" >/dev/null || refuse 'The draft receipt does not bind this release, reservation, and payload.'
  gh attestation verify "$work/receipt.json" --repo "$repo" \
    --cert-identity "https://github.com/$repo/.github/workflows/worker-image.yaml@refs/heads/main" \
    --source-ref refs/heads/main --source-digest "$source" --signer-digest "$source" --deny-self-hosted-runners >&2 ||
    refuse 'The original signer did not attest this draft receipt.'
  validate_assets false
}

if [[ $mode == verify ]]; then
  [[ $# == 8 ]]
  id=$1 run=$2 attempt=$3 source=$4 object=$5 reservation=$6 previous=$7 baseline=$8
  [[ $run =~ $id_pattern && $attempt =~ $id_pattern && $reservation =~ $id_pattern &&
     $source =~ ^[0-9a-f]{40}$ && $object =~ ^[0-9a-f]{40}$ && $previous =~ ^$semver$ &&
     ( $baseline == initial || $baseline =~ ^[0-9a-f]{40}$ ) ]]
  read_receipt
  sha256 "$work/receipt.json"
  exit 0
fi

[[ ${GITHUB_EVENT_NAME:-} == push && ${GITHUB_REF:-} == refs/heads/main &&
   ${GITHUB_WORKFLOW_REF:-} == "$repo/.github/workflows/release.yaml@refs/heads/main" ]]
source=${GITHUB_SHA:?source}
run=${GITHUB_RUN_ID:?workflow run}
attempt=${GITHUB_RUN_ATTEMPT:?workflow attempt}
object=${WORKER_TAG_OBJECT:?reservation object}
reservation=${RESERVATION_ATTEMPT:?reservation attempt}
previous=${PREVIOUS:?previous version}
key=${WORKER_RELEASE_KEY:?worker release key}
digest=${RELEASE_DIGEST:?signed worker digest}
[[ ${WORKER_IMAGE:?worker image} == "$image" && $digest =~ ^sha256:[0-9a-f]{64}$ &&
   $run =~ $id_pattern && $attempt =~ $id_pattern && $reservation =~ $id_pattern &&
   $source =~ ^[0-9a-f]{40}$ && $object =~ ^[0-9a-f]{40}$ && $key =~ ^[0-9a-f]{40}$ && $previous =~ ^$semver$ ]]
baseline=$(jq -er --arg tag "$tag" --arg object "$object" --arg previous "$previous" '
  .legion | select(.state == "reserved" and .tag == $tag and .tag_object == $object and .previous == $previous) |
  .notice_baseline | strings | select(. == "initial" or test("\\A[0-9a-f]{40}\\z"))
' <<< "${PLAN:?frozen release plan}")

guard() {
  [[ $("$scripts/release-current-source.sh" legion-v --tag "$tag" --tag-object "$object" \
    --worker-release-key "$key" --worker-notice-baseline "$previous" "$baseline") == current=true &&
     $("$scripts/release-worker-tip.sh") == true ]] || refuse 'The reservation, notice baseline, or current tip changed.'
}

manifest() {
  local targets archive name
  local -a names=(SHA256SUMS)
  targets=$(jq -er '.legion_targets[]' <<< "$PLAN")
  while IFS= read -r archive; do
    [[ $archive =~ ^[a-z0-9]+/[a-z0-9]+$ ]]
    names+=("legion-${archive/\//-}.tar.gz")
  done <<< "$targets"
  [[ $# == "${#names[@]}" && $# -gt 1 ]]
  for name in "${names[@]}"; do
    archive="assets/$name"
    [[ -f $archive && -s $archive && ! -L $archive ]]
    jq -cn --arg name "$name" --arg digest "sha256:$(sha256 "$archive")" \
      --argjson size "$(wc -c < "$archive")" '{name:$name,size:$size,digest:$digest}'
  done | jq -csS 'sort_by(.name) | select(length == (map(.name) | unique | length))'
}

if [[ $mode == begin ]]; then
  scanned_notes=${1:?reviewed release notes}
  shift
  [[ -f $scanned_notes && ! -L $scanned_notes && -s $scanned_notes && ${BODY_DIGEST:-} =~ ^[0-9a-f]{64}$ ]] ||
    refuse 'The scanned release body is missing.'
  notes="$work/scanned-notes.md"
  cp -- "$scanned_notes" "$notes"
  [[ $(sha256 "$notes") == "$BODY_DIGEST" ]] || refuse 'The release body no longer matches the verified digest.'
  manifest "$@" > "$work/manifest.json"
  [[ -s $work/manifest.json && $(release_state) == missing ]] || refuse 'Cannot create a new draft.'
  guard
  jq -cn --arg tag "$tag" --arg source "$source" --rawfile body "$notes" '
    {tag_name:$tag,name:$tag,draft:true,prerelease:false,body:$body,target_commitish:$source}
  ' > "$work/create.json"
  jq -jr '.body' "$work/create.json" | cmp -s -- "$notes" - ||
    refuse 'JSON encoding changed the scanned release body.'
  gh api --method POST "$endpoint" --input "$work/create.json" > "$work/created.json"
  id=$(jq -er --arg tag "$tag" 'select(.draft == true and .prerelease == false and .tag_name == $tag) | .id' "$work/created.json")
  read_draft
  jq -e --rawfile body "$notes" '.body == $body and .assets == []' "$work/draft.json" >/dev/null ||
    refuse 'The new draft no longer has its original body and empty asset list.'
  receipt=${RUNNER_TEMP:?temporary directory}/worker-draft-receipt.json
  jq -cn --arg repo "$repo" --arg source "$source" --arg tag "$tag" --arg object "$object" --arg image "$image" \
    --arg digest "$digest" --arg notes_sha "$(sha256 "$notes")" --arg previous "$previous" --arg baseline "$baseline" \
    --argjson id "$id" --argjson run "$run" --argjson attempt "$attempt" --argjson reservation "$reservation" \
    --slurpfile assets "$work/manifest.json" '
    {schema:"legion-worker-draft/v1",repository:$repo,run_id:$run,attempt:$attempt,source:$source,tag:$tag,
     tag_object:$object,reservation_attempt:$reservation,previous:$previous,notice_baseline:$baseline,image:$image,
     worker_digest:$digest,release_id:$id,notes_sha256:$notes_sha,assets:$assets[0]}
  ' > "$receipt"
  {
    cat -- "$notes"
    printf '\n<!-- legion-worker-draft %s -->\n' "$(base64 -w0 < "$receipt")"
  } > "$work/marked-notes"
  jq -cn --rawfile body "$work/marked-notes" '{body:$body}' > "$work/mark.json"
  read_draft
  jq -e --rawfile notes "$notes" '.body == $notes and .assets == []' "$work/draft.json" >/dev/null
  guard
  gh api --method PATCH "$endpoint/$id" --input "$work/mark.json" > "$work/marked.json"
  jq -e --rawfile body "$work/marked-notes" --argjson id "$id" '.id == $id and .draft and .body == $body' "$work/marked.json" >/dev/null
  printf 'draft_id=%s\n' "$id"
  exit 0
fi

[[ $mode == finish ]]
id=${1:?draft ID}
shift
manifest "$@" > "$work/manifest.json"
[[ -s $work/manifest.json ]]
read_receipt
receipt_hash=$(sha256 "$work/receipt.json")
verify_payload() {
  jq -e --arg digest "$digest" --slurpfile assets "$work/manifest.json" '
    .worker_digest == $digest and .assets == $assets[0]
  ' "$work/receipt.json" >/dev/null || refuse 'The signed worker or local release payload differs from the original draft.'
}
verify_payload
guard_draft() {
  read_receipt
  [[ $(sha256 "$work/receipt.json") == "$receipt_hash" ]] || refuse 'The original draft receipt changed.'
}
for asset in "$@"; do
  name=${asset##*/}
  [[ $asset == "assets/$name" && $name =~ ^(SHA256SUMS|legion-[a-z0-9]+-[a-z0-9]+\.tar\.gz)$ ]]
  guard_draft
  expected=$(jq -er --arg name "$name" '.assets[] | select(.name == $name) | .digest' "$work/receipt.json")
  [[ sha256:$(sha256 "$asset") == "$expected" ]]
  if jq -e --arg name "$name" 'any(.assets[]; .name == $name)' "$work/draft.json" >/dev/null; then continue; fi
  guard
  curl --fail-with-body --silent --show-error --proto '=https' --max-time 120 --request POST \
    --header "Authorization: Bearer ${GH_TOKEN:?release token}" --header 'Content-Type: application/octet-stream' \
    --data-binary "@$asset" "https://uploads.github.com/$endpoint/$id/assets?name=$name" > "$work/uploaded.json"
  jq -e --arg name "$name" --arg digest "$expected" '
    .name == $name and .state == "uploaded" and .digest == $digest
  ' "$work/uploaded.json" >/dev/null || refuse 'GitHub did not confirm the exact uploaded asset.'
done

guard_draft
validate_assets true
jq -cn --rawfile body "$work/notes" '{draft:false,body:$body}' > "$work/publish.json"
guard
gh api --method PATCH "$endpoint/$id" --input "$work/publish.json" > "$work/draft.json"
jq -e --argjson id "$id" --arg tag "$tag" --rawfile body "$work/notes" '
  .id == $id and .tag_name == $tag and .draft == false and .prerelease == false and
  (.published_at | type == "string" and length > 0) and .body == $body
' "$work/draft.json" >/dev/null || refuse 'GitHub did not confirm publication of the exact draft.'
validate_assets true
