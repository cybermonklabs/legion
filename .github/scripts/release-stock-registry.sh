#!/usr/bin/env bash
set -euo pipefail

hash() {
  local sum
  sum=$(sha256sum)
  printf 'sha256:%s\n' "${sum%% *}"
}

seed_archives() {
  local archives=$1 metadata=$2 path name arch leaf digest tmp
  local media=application/vnd.oci.image.manifest.v1+json
  mkdir -- "$metadata"
  shopt -s nullglob
  : > "$metadata/rows.jsonl"
  for path in "$archives"/*/*-amd64.oci.tar "$archives"/*/*-arm64.oci.tar; do
    name=${path##*/}; arch=${name%.oci.tar}; arch=${arch##*-}
    tmp=$(mktemp -d "$metadata/archive.XXXXXXXX")
    leaf=$(jq -cn --arg name "$name" --arg media "$media" '{schemaVersion:2,mediaType:$media,annotations:{fixture:$name}}')
    digest=$(printf '%s' "$leaf" | hash)
    mkdir -p "$tmp/blobs/sha256"
    printf '%s' "$leaf" > "$tmp/blobs/sha256/${digest#sha256:}"
    jq -cn --arg digest "$digest" --arg media "$media" --arg arch "$arch" --argjson size "${#leaf}" \
      '[{digest:$digest,mediaType:$media,size:$size,platform:{os:"linux",architecture:$arch}}]' > "$metadata/${digest#sha256:}.json"
    jq -cn --arg digest "$digest" '{manifests:[{digest:$digest}]}' > "$tmp/index.json"
    tar -cf "$path" -C "$tmp" index.json blobs
    jq -cn --arg path "${path#"$archives/"}" --arg digest "$digest" '{key:$path,value:$digest}' >> "$metadata/rows.jsonl"
  done
  [[ -s $metadata/rows.jsonl ]]
  jq -s 'from_entries' "$metadata/rows.jsonl" > "$metadata/archives.json"
}

index() {
  local metadata=$1 revision=$2 first=$3 second=$4
  jq -cn --arg revision "$revision" \
    --slurpfile a "$metadata/${first#sha256:}.json" --slurpfile b "$metadata/${second#sha256:}.json" '
      {schemaVersion:2,mediaType:"application/vnd.oci.image.index.v1+json",
       annotations:{"org.opencontainers.image.revision":$revision},manifests:($a[0]+$b[0])}'
}

registry_state() {
  local -a staging
  shopt -s nullglob
  staging=("$RUNNER_TEMP"/checked-images.*)
  [[ ${#staging[@]} == 1 ]]
  local directory="${staging[0]}/registry"
  if [[ ${STOCK_PERSIST_REGISTRY:-false} == true ]]; then directory="$RUNNER_TEMP/registry-state"; fi
  mkdir -p -- "$directory"
  printf '%s\n' "$directory"
}

registry_snapshot() (
  local path ref
  shopt -s nullglob
  for path in "$RUNNER_TEMP/registry-state"/sha256:*; do
    ref=${path##*/}
    [[ $ref =~ ^sha256:[0-9a-f]{64}$ && -f $path && ! -L $path ]]
    printf '%s\t%s\n' "$ref" "$(<"$path")"
  done
)

skopeo_fixture() {
  local arch source destination archive relative member digest expected file layout state ref
  case $1:$2 in
    inspect:--raw)
      printf '%s\n' '{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"platform":{"os":"linux","architecture":"amd64"}},{"platform":{"os":"linux","architecture":"arm64"}}]}' ;;
    inspect:--config)
      [[ $3 == oci:"$RUNNER_TEMP"/checked-images.*/dist-pair/legion-dist-"$BUILD_RUN-"[12].tar/image:verified ]]
      jq -cn --arg sha "${DIST_CONFIG_SHA:-$DIST_FIXTURE_SHA}" '{os:"linux",architecture:"amd64",config:{Labels:{"org.opencontainers.image.revision":$sha}}}' ;;
    --override-os:linux)
      arch=$4
      if [[ ${WRONG_CONFIG_FOR:-} == "$arch" ]]; then arch=${WRONG_CONFIG_ARCH:-other}; fi
      jq -cn --arg arch "$arch" '{os:"linux",architecture:$arch}' ;;
    copy:--all)
      [[ $3 == --preserve-digests ]]
      source=${@: -2:1}; destination=${!#}
      if [[ $destination == oci:* ]]; then
        if [[ -e $CALLS ]]; then
          printf 'The publisher began registry writes before all archives were staged.\n' >&2
          return 1
        fi
        [[ $source == oci-archive:"$RUNNER_TEMP/oci/"* && ${@: -4:1} == --digestfile ]]
        archive=${source#oci-archive:}; relative=${archive#"$RUNNER_TEMP/oci/"}
        layout=${destination#oci:}; layout=${layout%:verified}
        member=index.json
        case $relative in nats-hub-oci/*|postgres-fixture-oci/*|dist-pair/*) member=./index.json ;; esac
        expected=$(tar -xOf "$archive" "$member" | jq -er '.manifests[0].digest')
        case $relative in
          dist-pair/*) [[ $# == 7 && $4 == --digestfile ]]; digest=${LOCAL_DIST_DIGEST:-$expected}
            if [[ ${LOCAL_DIST_COPY_RC:-0} != 0 ]]; then exit "$LOCAL_DIST_COPY_RC"; fi ;;
          postgres-fixture-oci/*) digest=${LOCAL_FIXTURE_DIGEST:-$expected}
            if [[ ${LOCAL_FIXTURE_COPY_RC:-0} != 0 ]]; then exit "$LOCAL_FIXTURE_COPY_RC"; fi ;;
          intake-receiver-image-oci-arm64/*) digest=${LOCAL_LAST_DIGEST:-${LOCAL_TEST_IMAGE_DIGEST:-$expected}}
            if [[ ${LOCAL_LAST_COPY_RC:-0} != 0 ]]; then printf 'The last archive cannot be staged.\n' >&2; exit "$LOCAL_LAST_COPY_RC"; fi ;;
          *) digest=${LOCAL_TEST_IMAGE_DIGEST:-$expected} ;;
        esac
        if [[ $relative != dist-pair/* ]]; then [[ $# == 8 && $4 == --dest-oci-accept-uncompressed-layers && $5 == --digestfile ]]; fi
        mkdir -p "$layout"
        case $relative in *-amd64.oci.tar|*-arm64.oci.tar)
          [[ $expected =~ ^sha256:[0-9a-f]{64}$ ]]
          file=blobs/sha256/${expected#sha256:}
          mkdir -p "$layout/blobs/sha256"
          tar -xOf "$archive" "$file" > "$layout/$file" ;;
        esac
        printf '%s %s\n' "$source" "$destination" >> "$LAYOUTS"
        printf '%s\n' "$digest" > "${@: -3:1}"
      else
        [[ $source == oci:*:verified && $destination == docker://* ]]
        layout=${source#oci:}; layout=${layout%/image:verified}
        state=$(registry_state); ref=${destination#docker://}
        if [[ $ref == *@sha256:* ]]; then [[ $(<"$layout/digest") == "${ref##*@}" ]]; fi
        cp -- "$layout/digest" "$state/$(printf '%s' "$ref" | hash)"
        printf 'skopeo %s\n' "$*" >> "$CALLS"
      fi ;;
    *) return 92 ;;
  esac
}

docker_fixture() {
  local state ref destination digest annotation first second
  [[ $1:$2 == buildx:imagetools ]]
  state=$(registry_state)
  case $3:$4 in
    inspect:--format)
      ref=$6
      if [[ $ref == */project-worker:test-v2-* && $WORKER_DIGEST != "$DIGEST" ]]; then
        printf '%s\n' "$WORKER_DIGEST"
      elif [[ -f $state/$(printf '%s' "$ref" | hash) ]]; then
        if [[ -n ${FIXTURE_VISIBILITY:-} && $ref == */envoy:test-* ]]; then
          local seen=0
          if [[ -e $state/reads ]]; then seen=$(<"$state/reads"); fi
          printf '%s\n' "$((seen + 1))" > "$state/reads"
          if [[ $FIXTURE_VISIBILITY == denied ]]; then printf 'ERROR: denied\n' >&2; return 1; fi
          if ((seen < FIXTURE_VISIBILITY)); then printf 'ERROR: %s: not found\n' "$ref" >&2; return 1; fi
        fi
        cat "$state/$(printf '%s' "$ref" | hash)"
      else
        printf 'ERROR: %s: not found\n' "$ref" >&2
        return 1
      fi ;;
    create:--dry-run|create:--tag)
      annotation=${@: -3:1}; first=${@: -2:1}; second=${!#}
      [[ $annotation == index:org.opencontainers.image.revision=* ]]
      if [[ $4 == --dry-run ]]; then index "$STOCK_NATIVE" "${annotation##*=}" "${first##*@}" "${second##*@}"
      else
        destination=$5
        digest=$(index "$STOCK_NATIVE" "${annotation##*=}" "${first##*@}" "${second##*@}")
        printf '%s\n' "$(printf '%s' "$digest" | hash)" > "$state/$(printf '%s' "$destination" | hash)"
        printf 'docker %s\n' "$*" >> "$CALLS"
      fi ;;
    *) return 92 ;;
  esac
}

case ${0##*/} in
  docker) docker_fixture "$@" ;;
  skopeo) skopeo_fixture "$@" ;;
  *)
    case ${1:?fixture command} in
      seed) seed_archives "${@:2}" ;;
      index-digest) body=$(index "${@:2}"); printf '%s' "$body" | hash ;;
      snapshot) registry_snapshot ;;
      *) exit 2 ;;
    esac ;;
esac
