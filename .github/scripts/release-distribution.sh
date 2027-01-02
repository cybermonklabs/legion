#!/usr/bin/env bash
set -euo pipefail

scripts="$GITHUB_WORKSPACE/.github/scripts"
download="$RUNNER_TEMP/dist-download"

refuse() {
  printf '::error::%s\n' "$1" >&2
  exit 1
}

match_digest() {
  local file=$1 digest=$2 sum
  [[ -f $file && ! -L $file && -s $file ]] || return 1
  sum=$(sha256sum < "$file") || return
  [[ ${sum%% *} == "$digest" ]]
}

select_origin() {
  jq -ces --arg run "$GITHUB_RUN_ID" --arg attempt "$GITHUB_RUN_ATTEMPT" --arg source "$GITHUB_SHA" '
    def number: type == "string" and test("\\A[1-9][0-9]{0,14}\\z");
    def artifact:
      (.id | number) and (.digest | type == "string" and test("\\A[0-9a-f]{64}\\z"));
    select(length == 1) | .[0] |
    select(($run | number) and ($attempt | number) and ($source | test("\\A[0-9a-f]{40}\\z")) and
      .run == $run and .source == $source and (.attempt | number and tonumber <= ($attempt | tonumber)) and
      (.archive | artifact) and (.inventory | artifact) and .archive.id != .inventory.id) |
    "legion-dist-\($run)-\(.attempt)" as $stem |
    select(.archive.name == "\($stem).tar" and .inventory.name == "\($stem).txt")
  ' <<< "$DIST_ORIGIN" || refuse 'The distribution needs both artifact origins from the producing attempt.'
}

require_worker_tip() {
  local current_tip
  current_tip=$("$scripts/release-worker-tip.sh") && [[ $current_tip == true ]] ||
    refuse 'The distribution needs a worker proof for the current main tip. See docs/kubernetes/worker-image.md#release-run-recovery.'
}

require_public_reservation() {
  test "$("$scripts/release-current-source.sh" --legion-release-state "legion-v$LEGION")" = public
  test "$("$scripts/release-registry-image.sh" --worker-reservation "$LEGION")" = "${WORKER_TAG_OBJECT:?}"
}

require_distribution_source() {
  local current
  local -a notice=()
  if [[ -n $NOTICE_BASELINE ]]; then
    notice=(--worker-notice-baseline "$PREVIOUS" "$NOTICE_BASELINE")
  fi
  current=$("$scripts/release-current-source.sh" legion-v --tag "legion-v$LEGION" \
    --tag-object "${WORKER_TAG_OBJECT:?}" --worker-release-key "${WORKER_RELEASE_KEY:?}" "${notice[@]}")
  [[ $current == current=true ]]
  require_public_reservation
  require_worker_tip
}

inspect_distribution() {
  "$scripts/release-registry-image.sh" "$DIST_IMAGE:$LEGION" worker-image.yaml "$DIST_DIGEST"
}

case ${1:?distribution action} in
  record)
    source=${2:?selected commit}
    archive_id=${3:?archive ID}
    archive_digest=${4:?archive digest}
    inventory_id=${5:?inventory ID}
    inventory_digest=${6:?inventory digest}
    number='^[1-9][0-9]{0,14}$'
    [[ $GITHUB_RUN_ID =~ $number && $GITHUB_RUN_ATTEMPT =~ $number &&
       $source =~ ^[0-9a-f]{40}$ && $archive_id =~ $number && $inventory_id =~ $number &&
       $archive_id != "$inventory_id" && $archive_digest =~ ^[0-9a-f]{64}$ &&
       $inventory_digest =~ ^[0-9a-f]{64}$ ]] || refuse 'Invalid distribution artifact identity from the uploads.'
    stem="legion-dist-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT"
    match_digest "$RUNNER_TEMP/$stem.tar" "$archive_digest" &&
      match_digest "$RUNNER_TEMP/$stem.txt" "$inventory_digest" ||
      refuse 'The distribution upload digests do not match the archive and inventory.'
    origin=$(jq -cn --arg run "$GITHUB_RUN_ID" --arg attempt "$GITHUB_RUN_ATTEMPT" --arg source "$source" \
      --arg stem "$stem" --arg aid "$archive_id" --arg ad "$archive_digest" \
      --arg iid "$inventory_id" --arg inv "$inventory_digest" '
      {run:$run,attempt:$attempt,source:$source,archive:{name:($stem+".tar"),id:$aid,digest:$ad},
        inventory:{name:($stem+".txt"),id:$iid,digest:$inv}}
    ')
    printf 'origin=%s\n' "$origin"
    ;;
  check)
    [[ $LEGION_STATE == reserved && $LEGION_EMBED_READY == true &&
       $DIST_IMAGE == "ghcr.io/$GITHUB_REPOSITORY-dist" && $DIST_DIGEST =~ ^sha256:[0-9a-f]{64}$ ]]
    origin=$(select_origin)
    require_worker_tip
    require_public_reservation
    held=$(inspect_distribution)
    if [[ -n $held ]]; then
      printf 'present=true\n' >> "$GITHUB_OUTPUT"
    else
      mkdir "$download"
      ids=$(jq -er '[.archive.id, .inventory.id] | join(",")' <<< "$origin")
      printf '%s\n' "$origin" > "$RUNNER_TEMP/dist-origin.json"
      printf 'ids=%s\n' "$ids" >> "$GITHUB_OUTPUT"
    fi
    ;;
  layout)
    archive=$(jq -er '.archive.name' "$RUNNER_TEMP/dist-origin.json")
    inventory=$(jq -er '.inventory.name' "$RUNNER_TEMP/dist-origin.json")
    shopt -s dotglob nullglob
    files=("$download"/*)
    [[ -d $download && ! -L $download && ${#files[@]} == 2 ]] &&
      match_digest "$download/$archive" "$(jq -er '.archive.digest' "$RUNNER_TEMP/dist-origin.json")" &&
      match_digest "$download/$inventory" "$(jq -er '.inventory.digest' "$RUNNER_TEMP/dist-origin.json")" ||
      refuse 'The exact distribution download did not match both artifact origins.'
    skopeo copy --all --preserve-digests --digestfile "$RUNNER_TEMP/dist.digest" \
      "oci-archive:$download/$archive" "oci:$RUNNER_TEMP/dist-layout"
    test "$(<"$RUNNER_TEMP/dist.digest")" = "$DIST_DIGEST"
    ;;
  attest)
    require_distribution_source
    ;;
  publish)
    require_worker_tip
    require_public_reservation
    held=$(inspect_distribution)
    if [[ -z $held ]]; then
      test "$PRESENT" != true
      require_distribution_source
      skopeo copy --all --preserve-digests "oci:$RUNNER_TEMP/dist-layout" "docker://$DIST_IMAGE:$LEGION"
      held=$(inspect_distribution)
      test -n "$held"
    fi
    printf '\n## Distribution image\n\n%s@%s (%s)\n' "$DIST_IMAGE" "$DIST_DIGEST" "$LEGION" >> "$GITHUB_STEP_SUMMARY"
    ;;
  *) exit 2 ;;
esac
