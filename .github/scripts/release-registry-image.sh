#!/usr/bin/env bash
set -euo pipefail

errors=$(mktemp)
trap 'rm -f -- "$errors"' EXIT
digest_pattern='^sha256:[0-9a-f]{64}$'
worker_heading='^[ \t]*#{1,6}[ \t]+Worker image([ \t]+#*)?[ \t]*$'

inspect_digest() {
  local ref=$1 digest stop_token
  if digest=$(docker buildx imagetools inspect --format '{{.Manifest.Digest}}' "$ref" 2>"$errors"); then
    if [[ ! $digest =~ $digest_pattern ]]; then
      printf 'Registry returned an invalid digest for %s.\n' "$ref" >&2
      return 1
    fi
    printf '%s\n' "$digest"
  elif [ "$(tail -n 1 "$errors")" != "ERROR: $ref: not found" ]; then
    # Keep both markers and the diagnostic on one stream; the runner reads stdout and stderr independently.
    stop_token=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n') || return 1
    [[ $stop_token =~ ^[0-9a-f]{32}$ ]] || return 1
    printf '::stop-commands::%s\n' "$stop_token" >&2 || return 1
    cat -- "$errors" >&2 || :
    printf '\n::%s::\n' "$stop_token" >&2 || :
    return 1
  fi
}

require_digest() {
  local ref=$1 digest=$2 expected=$3
  if [ -n "$expected" ] && [ "$digest" != "$expected" ]; then
    printf '%s holds digest %s; expected %s.\n' "$ref" "$digest" "$expected" >&2
    return 1
  fi
}

verify_attestation() {
  local subject=$1 signer=$2 source=$3
  gh attestation verify "$subject" --repo "$GITHUB_REPOSITORY" \
    --cert-identity "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/.github/workflows/$signer@refs/heads/main" \
    --cert-oidc-issuer https://token.actions.githubusercontent.com \
    --source-ref refs/heads/main --source-digest "$source" --deny-self-hosted-runners "${@:4}"
}

verify_image() {
  local ref=$1 digest=$2 signer=$3 source=$4
  verify_attestation "oci://${ref%:*}@$digest" "$signer" "$source" >&2
}

inspect_image() {
  local ref=${1:?image with version tag} signer=${2:?release signer workflow}
  local expected=${3:-} allow_unsigned=${4:-} digest
  digest=$(inspect_digest "$ref") || return 1
  [ -n "$digest" ] || return 0
  require_digest "$ref" "$digest" "$expected" || return 1
  if verify_image "$ref" "$digest" "$signer" "$GITHUB_SHA"; then
    printf 'digest=%s\nsigned=true\n' "$digest"
  elif [ "$allow_unsigned" = --allow-unsigned ] && [ "$digest" = "$expected" ]; then
    printf 'digest=%s\nsigned=false\n' "$digest"
  else
    printf '%s has neither the expected digest nor the current release attestation.\n' "$ref" >&2
    return 1
  fi
}

worker_release_digest() {
  local image=$1
  jq -er --arg image "$image" --arg digest_pattern "$digest_pattern" --arg heading "$worker_heading" '
    (.body // "" | gsub("\r\n"; "\n") | split("\n")) as $lines
    | [range($lines | length)
       | select($lines[.] | test($heading; "i"))] as $headings
    | if ($headings | length) == 0 then ""
      elif ($headings | length) != 1 then empty
      else $headings[0] as $i
      | $lines[$i + 2] as $ref
      | ("`" + $image + "@") as $prefix
      | ([$lines[$i + 3:][] | select(length > 0)][0] // "##") as $next
      | select($lines[$i] == "## Worker image" and $lines[$i + 1] == ""
               and ($next | test("^#{1,2}( |$)"))
               and ($ref | type == "string" and startswith($prefix) and endswith("`")))
      | $ref | ltrimstr($prefix) | rtrimstr("`") | select(test($digest_pattern))
      end'
}

worker_notes() {
  local image=$1 digest=$2 file=$3 body parsed
  [[ $digest =~ $digest_pattern ]] || return 1
  # Changie can render a user-supplied heading, including inside an indented list.
  body=$(jq -Rr --arg heading "$worker_heading" '
    sub("\r$"; "") | if test($heading; "i") then sub("#"; "\\#") else . end
  ' "$file") || return 1
  printf -v body '%s\n\n## Worker image\n\n`%s@%s`' "$body" "$image" "$digest"
  parsed=$(printf '%s' "$body" | jq -Rs '{body:.}' | worker_release_digest "$image") || return 1
  [[ $parsed == "$digest" ]] || return 1
  printf '%s\n' "$body"
}

worker_release_tag() {
  local ref=$1
  git ls-remote origin "$ref" "$ref^{}" | jq -Rser --arg ref "$ref" '
    select(endswith("\n")) | split("\n") | .[:-1] | map(split("\t")) as $rows |
    select(all($rows[]; length == 2 and (.[0] | test("\\A[0-9a-f]{40}\\z")) and
      (.[1] == $ref or .[1] == ($ref + "^{}")))) |
    [$rows[] | select(.[1] == $ref) | .[0]] as $direct |
    [$rows[] | select(.[1] == ($ref + "^{}")) | .[0]] as $peeled |
    select(($direct | length) == 1 and ($peeled | length) <= 1) |
    [$direct[0], ($peeled[0] // $direct[0])] | @tsv'
}

worker_reservation() {
  local version=${1:?Legion version} identity
  local part='(0|[1-9][0-9]*)'
  [[ $# == 1 && $version =~ ^$part\.$part\.$part$ ]] || return 1
  if ! identity=$(worker_release_tag "refs/tags/legion-v$version") ||
     [[ ${identity#*$'\t'} != "${GITHUB_SHA:?release source}" ]]; then
    printf 'Could not verify the reserved source for legion-v%s.\n' "$version" >&2
    return 1
  fi
  printf '%s\n' "${identity%%$'\t'*}"
}

worker_release_capable() {
  local source=$1 workflow=.github/workflows/worker-image.yaml entry contents
  if ! git --no-replace-objects cat-file -e "$source^{commit}" 2>/dev/null; then
    git --no-replace-objects fetch --quiet --depth=1 --no-tags --no-write-fetch-head origin "$source" || return 1
  fi
  entry=$(git --no-replace-objects ls-tree "$source" -- "$workflow") || return 1
  if [[ -z $entry ]]; then echo false; return; fi
  contents=$(git --no-replace-objects cat-file blob "$source:$workflow") || return 1
  if grep -Fxq '      - id: worker_release_attest' <<< "$contents"; then echo true; else echo false; fi
}

worker_release_binding() {
  local ref=$1 tag=$2 image=$3 digest=$4
  jq -cn --arg ref "$ref" --arg object "${tag%%$'\t'*}" --arg source "${tag#*$'\t'}" \
    --arg image "$image" --arg digest "$digest" \
    '{kind:"legion-worker-release/v1",ref:$ref,tag_object:$object,source:$source,image:$image,digest:$digest}'
}

verify_worker_release_binding() (
  local ref=$1 tag=$2 image=$3 digest=$4 source=${2#*$'\t'} binding
  binding=$(mktemp)
  trap 'rm -f -- "$binding"' EXIT
  worker_release_binding "$ref" "$tag" "$image" "$digest" > "$binding" || return 1
  verify_attestation "$binding" worker-image.yaml "$source" --signer-digest "$source" >&2
)

read_worker_release() {
  local tag=$1 release
  if ! release=$(gh api "repos/$GITHUB_REPOSITORY/releases/tags/$tag"); then
    printf 'Could not read GitHub Release %s.\n' "$tag" >&2
    return 1
  fi
  if ! jq -e --arg tag "$tag" '
    .tag_name == $tag and .draft == false and .prerelease == false
    and (.published_at | type == "string" and length > 0)
    and has("body") and (.body | . == null or type == "string")
    and (.assets | type == "array")
  ' <<< "$release" >/dev/null; then
    printf 'Release %s is not a published regular release.\n' "$tag" >&2
    return 1
  fi
  printf '%s\n' "$release"
}

require_worker_assets() {
  local tag=$1 release=$2
  if ! jq -e --args '
    .assets as $assets
    | all($ARGS.positional[]; . as $name
      | any($assets[]; .name == $name and .state == "uploaded" and (.size | type == "number" and . > 0)))
  ' "${@:3}" <<< "$release" >/dev/null; then
    printf 'Release %s is missing one or more required assets.\n' "$tag" >&2
    return 1
  fi
}

worker_release_asset_set() {
  local tag=$1 release=$2
  if ! jq -ce --args '
    def ordinal: type == "number" and . > 0 and . <= 9007199254740991 and . == floor;
    .id as $release_id |
    [.assets[] | select(.name as $name | $ARGS.positional | index($name))] | sort_by(.name) |
    select(($release_id | ordinal) and
      map(.name) == ($ARGS.positional | sort) and
      length == (map(.id) | unique | length) and
      all(.[]; .state == "uploaded" and (.id | ordinal) and (.size | ordinal) and
        (.digest | type == "string" and test("\\Asha256:[0-9a-f]{64}\\z")))) |
    {release_id: $release_id, assets: map({id, name, digest, size})}
  ' "${@:3}" <<< "$release"; then
    printf 'Release %s has ambiguous or invalid metadata for required assets.\n' "$tag" >&2
    return 1
  fi
}

verify_worker_release_assets() (
  local tag=$1 source=$2 assets=$3 rows work name id digest size sum
  work=$(mktemp -d) || return 1
  trap 'rm -rf -- "$work"' EXIT
  rows=$(jq -er '.assets[] | [.name, .id, .digest, .size] | @tsv' <<< "$assets") || return 1
  while IFS=$'\t' read -r name id digest size; do
    if ! gh api --method GET -H 'Accept: application/octet-stream' \
      "repos/$GITHUB_REPOSITORY/releases/assets/$id" > "$work/$name"; then
      printf 'Could not download required asset %s for %s.\n' "$name" "$tag" >&2
      return 1
    fi
    sum=$(sha256sum < "$work/$name") || return 1
    if [[ sha256:${sum%% *} != "$digest" || $(wc -c < "$work/$name") != "$size" ]]; then
      printf 'Release %s asset %s differs from its published digest or size.\n' "$tag" "$name" >&2
      return 1
    fi
    if [[ $name == SHA256SUMS ]]; then
      if ! jq -r '.assets[] | select(.name != "SHA256SUMS") | "\(.digest | ltrimstr("sha256:"))  \(.name)"' \
        <<< "$assets" | cmp -s -- "$work/$name" -; then
        printf 'Release %s SHA256SUMS does not match its required archives.\n' "$tag" >&2
        return 1
      fi
    elif ! verify_attestation "$work/$name" worker-image.yaml "$source" --signer-digest "$source" --format json |
      jq -e --arg name "$name" --arg sha "${digest#sha256:}" '
        any(.[]; any(.verificationResult.statement.subject[]?;
          (.name | strings | split("/") | last) == $name and .digest.sha256 == $sha))
      ' >/dev/null; then
      printf 'Release %s archive %s has no matching provenance from its signer.\n' "$tag" "$name" >&2
      return 1
    fi
  done <<< "$rows"
)

published_worker() {
  local mode=$1 verify_existing=false
  if [[ $mode == --complete-worker && ${2:-} == --verify-existing ]]; then
    verify_existing=true
    shift
  fi
  local image=${2:?worker image repository} version=${3:?Legion version} expected=${4:-}
  local number='(0|[1-9][0-9]*)'
  if [[ $# -gt 4 || ! $version =~ ^$number\.$number\.$number$ ||
        $image == -* || $image == *@* || ${image##*/} == *:* || $image == *[[:space:]]* ||
        ( $# -eq 4 && ! $expected =~ $digest_pattern ) ||
        ( $mode == --worker-release-binding && -z $expected ) ]]; then
    printf 'Usage: release-registry-image.sh %s IMAGE VERSION [EXPECTED_DIGEST]\n' "$mode" >&2
    return 1
  fi

  local tag="legion-v$version" ref="$image:$version" tag_ref="refs/tags/legion-v$version"
  local held release published identity source capable source_ref available
  if [[ $mode == --worker-release-binding ]]; then
    identity=$(worker_release_tag "$tag_ref") || return 1
    if [[ ${identity#*$'\t'} != "$GITHUB_SHA" ]]; then
      printf 'Git tag %s does not identify the expected release commit.\n' "$tag" >&2
      return 1
    fi
    if [[ -n ${WORKER_TAG_OBJECT:-} && ${identity%%$'\t'*} != "$WORKER_TAG_OBJECT" ]]; then
      printf 'Reservation %s changed before worker binding.\n' "$tag" >&2
      return 1
    fi
    worker_release_binding "$tag_ref" "$identity" "$image" "$expected"
    return
  fi
  held=$(inspect_digest "$ref") || return 1
  if [[ $mode == --worker-missing ]]; then
    if [[ -z $held ]]; then
      identity=$(worker_release_tag "$tag_ref") || return 1
      capable=$(worker_release_capable "${identity#*$'\t'}") || return 1
      if [[ $capable == true ]]; then
        release=$(read_worker_release "$tag") || return 1
        published=$(worker_release_digest "$image" <<< "$release") || return 1
        if [[ -n $published ]]; then echo missing=true; return; fi
      fi
    fi
    echo missing=false
    return
  fi
  if [ -n "$held" ]; then
    if [[ $mode == --complete-worker ]]; then
      [[ $verify_existing == true || -n $expected ]] || return 0
      require_digest "$ref" "$held" "$expected" || return 1
    fi
  elif [[ $mode == --worker-cache ]]; then
    return 1
  fi

  release=$(read_worker_release "$tag") || return 1

  if ! published=$(worker_release_digest "$image" <<< "$release") ||
    [[ -z $published && ( $verify_existing == true || -n $expected ) ]]; then
    printf 'Release %s must contain one valid Worker image section for %s.\n' "$tag" "$image" >&2
    return 1
  fi
  if [ -z "$published" ]; then
    [[ $mode == --complete-worker ]] || return 1
    printf 'Release %s has no Worker image section. Skipping the registry alias.\n' "$tag"
    return 0
  fi
  require_digest "Release $tag" "$published" "$expected" || return 1

  identity=$(worker_release_tag "$tag_ref") || return 1
  source=${identity#*$'\t'}
  if [[ -n $expected && $source != "$GITHUB_SHA" ]]; then
    printf 'Git tag %s does not identify the expected release commit.\n' "$tag" >&2
    return 1
  fi
  if [[ -n ${WORKER_TAG_OBJECT:-} && ${identity%%$'\t'*} != "$WORKER_TAG_OBJECT" ]]; then
    printf 'Reservation %s changed before worker alias completion.\n' "$tag" >&2
    return 1
  fi
  if [[ $mode == --complete-worker ]]; then
    capable=$(worker_release_capable "$source") || return 1
    if [[ $capable == false ]]; then
      printf 'The original signer of %s does not bind releases to worker version tags.\n' "$tag" >&2
      [[ $verify_existing == false && -z $expected ]]
      return
    fi
  fi

  local targets target
  local -a assets=(SHA256SUMS)
  if ! targets=$(git --no-replace-objects cat-file blob "$source:.github/go-release-targets.json" | jq -ers '
       select(length == 1) | .[0].legion
       | select(type == "array" and length > 0)
       | select(all(.[]; type == "string" and test("\\A[a-z0-9]+/[a-z0-9]+\\z")))
       | .[]
     '); then
    printf 'Could not read the Legion archive targets at %s for %s.\n' "$source" "$tag" >&2
    return 1
  fi
  while IFS= read -r target; do
    assets+=("legion-${target%/*}-${target#*/}.tar.gz")
  done <<< "$targets"
  require_worker_assets "$tag" "$release" "${assets[@]}" || return 1

  if [[ $mode == --worker-cache ]]; then
    require_digest "$ref" "$held" "$published" || return 1
    git merge-base --is-ancestor "$source" "$GITHUB_SHA" || return 1
    capable=$(worker_release_capable "$source") || return 1
    if [[ $capable == true ]]; then
      verify_worker_release_binding "$tag_ref" "$identity" "$image" "$published" || return 1
    fi
    verify_image "$ref" "$published" worker-image.yaml "$source" || return 1
    printf 'type=registry,ref=%s@%s\n' "$image" "$published"
    return
  fi
  verify_worker_release_binding "$tag_ref" "$identity" "$image" "$published" || return 1
  if [ -n "$held" ]; then
    require_digest "$ref" "$held" "$published" || return 1
    verify_image "$ref" "$held" worker-image.yaml "$source"
    return
  fi
  source_ref="$image@$published"
  available=$(inspect_digest "$source_ref") || return 1
  require_digest "$source_ref" "$available" "$published" || return 1
  verify_image "$ref" "$published" worker-image.yaml "$source" || return 1
  local verified_assets
  verified_assets=$(worker_release_asset_set "$tag" "$release" "${assets[@]}") || return 1
  verify_worker_release_assets "$tag" "$source" "$verified_assets" || return 1
  # The push signer and exact repair may finish verifying the same release concurrently.
  held=$(inspect_digest "$ref") || return 1
  if [ -n "$held" ]; then
    require_digest "$ref" "$held" "$published"
    return
  fi
  local current current_digest current_assets current_tag
  current=$(read_worker_release "$tag") || return 1
  current_digest=$(worker_release_digest "$image" <<< "$current") || return 1
  require_digest "Release $tag" "$current_digest" "$published" || return 1
  current_assets=$(worker_release_asset_set "$tag" "$current" "${assets[@]}") || return 1
  if [[ $current_assets != "$verified_assets" ]]; then
    printf 'Release %s assets changed during worker alias verification.\n' "$tag" >&2
    return 1
  fi
  current_tag=$(worker_release_tag "$tag_ref") || return 1
  if [[ $current_tag != "$identity" ]]; then
    printf 'Git tag %s changed during worker alias verification.\n' "$tag" >&2
    return 1
  fi
  if [[ -v CHECKED_TIP ]]; then
    local current_tip
    if ! current_tip=$("$(dirname -- "$0")/release-worker-tip.sh") || [[ $current_tip != true ]]; then
      printf 'The worker input proof does not match main. Refusing the registry alias for %s.\n' "$tag" >&2
      return 1
    fi
  fi
  skopeo copy --all --preserve-digests "docker://$source_ref" "docker://$ref" || return 1
  held=$(inspect_digest "$ref") || return 1
  require_digest "$ref" "$held" "$published"
}

# Read the same single-platform manifest the signer selected. The daemon verifies layer
# contents against the config's rootfs IDs when it loads the image. Never start the container.
worker_installed_bundles() (
  local source=$1 digest=$2 scratch image container= config actual bundle dest marker owned_image_id=
  local keep=false
  [[ $# == 2 && $digest =~ $digest_pattern ]] || return 1
  scratch=$(mktemp -d "${RUNNER_TEMP:?}/worker-installed.XXXXXXXX") || return 1
  image="worker-inspection:${scratch##*.}"
  cleanup() {
    local current_image_id
    if [ -n "$container" ]; then docker rm -v "$container" >/dev/null 2>&1 || :; fi
    if [[ -n $owned_image_id ]] &&
       current_image_id=$(docker image inspect --format '{{.Id}}' "$image" 2>/dev/null) &&
       [[ $current_image_id == "$owned_image_id" ]]; then
      docker image rm "$image" >/dev/null 2>&1 || :
    fi
    if ! "$keep"; then rm -rf -- "$scratch"; fi
    rm -f -- "$errors"
  }
  trap cleanup EXIT
  skopeo inspect --raw "$source" > "$scratch/manifest.json" || return 1
  actual=$(sha256sum -- "$scratch/manifest.json") || return 1
  [[ "sha256:${actual%% *}" == "$digest" ]] || return 1
  config=$(jq -ers --arg digest "$digest_pattern" '
    select(length == 1) | .[0] |
    select(.schemaVersion == 2 and
      (.mediaType | IN("application/vnd.oci.image.manifest.v1+json",
                       "application/vnd.docker.distribution.manifest.v2+json")) and
      (.layers | type == "array" and length > 0) and (.manifests == null)) |
    .config.digest | strings | select(test($digest))
  ' "$scratch/manifest.json") || return 1
  actual=$(docker image ls --quiet --filter "reference=$image") || return 1
  if [[ -n $actual ]]; then
    printf 'Temporary worker inspection tag is already in use: %s\n' "$image" >&2
    return 1
  fi
  skopeo copy "$source" "docker-daemon:$image" >/dev/null || return 1
  actual=$(docker image inspect --format '{{.Id}}' "$image") || return 1
  [[ $actual == "$config" ]] || return 1
  owned_image_id=$actual
  container=$(docker create --pull=never --network=none --read-only --entrypoint /bin/false "$config") ||
    return 1
  [[ $container =~ ^[0-9a-f]{64}$ ]] || { container=; return 1; }
  actual=$(docker container inspect --format '{{.Image}} {{len .Mounts}}' "$container") || return 1
  [[ $actual == "$config 0" ]] || return 1
  for bundle in claude-envoy codex-envoy; do
    dest="$scratch/$bundle/packages/claude-envoy"
    mkdir -p -- "${dest%/*}" || return 1
    docker cp "$container:/opt/legion/$bundle" "$dest" >/dev/null 2>&1 || return 1
    [[ -d $dest && ! -L $dest ]] || return 1
    actual=$(find -P "$dest" ! -type d ! -type f -printf x -quit 2>/dev/null) || return 1
    [[ -z $actual ]] || return 1
    case $bundle in
      claude-envoy) marker=legion/codex-role-server.js ;;
      codex-envoy) marker=bin/dispatch ;;
    esac
    [[ -f $dest/$marker && -s $dest/$marker && -d $dest/dist ]] || return 1
    actual=$(find -P "$dest/dist" -type f -size +0c -printf x -quit 2>/dev/null) || return 1
    [[ $actual == x ]] || return 1
  done
  printf 'directory=%s\ndigest=%s\n' "$scratch" "$digest" || return 1
  keep=true
)

case ${1:-} in
  --worker-notes) worker_notes "${@:2}" ;;
  --worker-reservation) worker_reservation "${@:2}" ;;
  --worker-installed-bundles) worker_installed_bundles "${@:2}" ;;
  --worker-cache) published_worker "$@" || exit 0 ;;
  --worker-release-binding | --worker-missing | --complete-worker) published_worker "$@" ;;
  *) inspect_image "$@" ;;
esac
