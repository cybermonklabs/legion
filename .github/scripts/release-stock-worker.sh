#!/usr/bin/env bash
set -euo pipefail

hash() {
  local sum
  sum=$(sha256sum)
  printf '%s\n' "${sum%% *}"
}

ordinal() {
  local sum
  sum=$(printf '%s' "$1" | hash)
  printf '%s\n' "$((16#${sum:0:12} + 1))"
}

seed_image() (
  local archive=$1 revision=${2:-} labels='{}' root layer config manifest media directory
  if (( $# == 3 )); then labels=$3; fi
  [[ -z $revision || $revision =~ ^[0-9a-f]{40}$ ]]
  root=$(mktemp -d)
  trap 'rm -rf -- "$root"' EXIT
  for directory in claude-envoy/dist claude-envoy/legion codex-envoy/dist codex-envoy/bin; do
    mkdir -p -- "$root/fs/opt/legion/$directory"
    printf 'fixture %s\n' "$directory" > "$root/fs/opt/legion/$directory/fixture"
  done
  printf 'fixture Claude\n' > "$root/fs/opt/legion/claude-envoy/legion/codex-role-server.js"
  printf 'fixture Codex\n' > "$root/fs/opt/legion/codex-envoy/bin/dispatch"
  mkdir -p -- "$root/oci/blobs/sha256"
  tar --format=gnu --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$root/layer" -C "$root/fs" opt
  layer=$(hash < "$root/layer")
  mv -- "$root/layer" "$root/oci/blobs/sha256/$layer"
  jq -cn --arg layer "$layer" --arg revision "$revision" --argjson labels "$labels" '
    {architecture:"amd64",os:"linux",rootfs:{type:"layers",diff_ids:[("sha256:"+$layer)]}}
    | ($labels | if $revision == "" then . else .["org.opencontainers.image.revision"]=$revision end) as $metadata
    | if ($metadata | length) == 0 then . else .config.Labels=$metadata end
  ' > "$root/config"
  config=$(hash < "$root/config")
  mv -- "$root/config" "$root/oci/blobs/sha256/$config"
  media=application/vnd.oci.image.manifest.v1+json
  jq -cn --arg layer "$layer" --arg config "$config" --arg media "$media" \
    --argjson layer_size "$(wc -c < "$root/oci/blobs/sha256/$layer")" \
    --argjson config_size "$(wc -c < "$root/oci/blobs/sha256/$config")" '
    {schemaVersion:2,mediaType:$media,
     config:{mediaType:"application/vnd.oci.image.config.v1+json",digest:("sha256:"+$config),size:$config_size},
     layers:[{mediaType:"application/vnd.oci.image.layer.v1.tar",digest:("sha256:"+$layer),size:$layer_size}]}
  ' > "$root/manifest"
  manifest=$(hash < "$root/manifest")
  mv -- "$root/manifest" "$root/oci/blobs/sha256/$manifest"
  jq -cn --arg digest "$manifest" --arg media "$media" --argjson size "$(wc -c < "$root/oci/blobs/sha256/$manifest")" '
    {schemaVersion:2,manifests:[{mediaType:$media,digest:("sha256:"+$digest),size:$size}]}
  ' > "$root/oci/index.json"
  printf '{"imageLayoutVersion":"1.0.0"}\n' > "$root/oci/oci-layout"
  tar -cf "$archive" -C "$root/oci" index.json oci-layout blobs
)

if [[ ${1:-} == seed ]]; then
  [[ $# == 2 || $# == 3 || $# == 4 ]]
  seed_image "${@:2}"
  exit
fi

store=${RELEASES:?fixture release state}/.stock-worker
image="ghcr.io/${GITHUB_REPOSITORY:?fixture repository}-worker"
endpoint="repos/$GITHUB_REPOSITORY/releases"
daemon=${RUNNER_TEMP:?fixture job directory}/stock-worker-daemon
operation=${1:?stock worker transport operation}
shift

record_event() {
  printf '%s' "$1" >> "$EVENTS"
  shift
  printf '\t%s' "$@" >> "$EVENTS"
  printf '\n' >> "$EVENTS"
}

layout_for() {
  case $1 in
    oci:"$RUNNER_TEMP/worker-oci") printf '%s\n' "${1#oci:}" ;;
    docker://"$image"@sha256:*) printf '%s\n' "$store/layouts/${1##*@sha256:}" ;;
    *) return 2 ;;
  esac
}

image_digest() { jq -er '.manifests | select(length == 1) | .[0].digest' "$1/index.json"; }
manifest_file() { local digest; digest=$(image_digest "$1"); printf '%s/blobs/sha256/%s\n' "$1" "${digest#sha256:}"; }
registry_ref() { printf '%s/refs/%s\n' "$store" "$(printf '%s' "$1" | hash)"; }

skopeo_fixture() {
  local layout digest ref file
  case "$*" in
    "inspect --raw oci:$RUNNER_TEMP/worker-oci"|"inspect --raw docker://$image@sha256:"*)
      layout=$(layout_for "$3")
      cat -- "$(manifest_file "$layout")" ;;
    "inspect --config docker://$image@sha256:"*)
      [[ $# == 3 ]]
      layout=$(layout_for "$3")
      digest=$(jq -er '.config.digest' "$(manifest_file "$layout")")
      cat -- "$layout/blobs/sha256/${digest#sha256:}" ;;
    "copy --all --preserve-digests --digestfile $RUNNER_TEMP/worker.digest oci-archive:$RUNNER_TEMP/worker.oci.tar oci:$RUNNER_TEMP/worker-oci")
      layout=${7#oci:}
      mkdir -- "$layout"
      tar -xf "${6#oci-archive:}" -C "$layout"
      image_digest "$layout" > "$5" ;;
    "copy "*" docker-daemon:worker-inspection:"*)
      [[ $# == 3 ]]; layout=$(layout_for "$2")
      mkdir -- "$daemon"
      printf '%s\n' "$layout" > "$daemon/layout"
      printf '%s\n' "${3#docker-daemon:}" > "$daemon/image"
      jq -er '.config.digest' "$(manifest_file "$layout")" > "$daemon/config" ;;
    "copy --all --preserve-digests oci:$RUNNER_TEMP/worker-oci docker://$image:sha-"*|\
    "copy --all --preserve-digests docker://$image@sha256:"*" docker://$image:"*)
      [[ $# == 5 ]]; layout=$(layout_for "$4"); digest=$(image_digest "$layout"); ref=${5#docker://}
      mkdir -p -- "$store/refs" "$store/layouts"
      if [[ $4 == oci:* && ! -d $store/layouts/${digest#sha256:} ]]; then
        cp -a -- "$layout" "$store/layouts/${digest#sha256:}"
      fi
      for file in "$ref" "$image@$digest"; do printf '%s\n' "$digest" > "$(registry_ref "$file")"; done
      record_event worker-copy "$4" "$5"
      record_event image "$ref" ;;
    *) return 2 ;;
  esac
}

docker_fixture() {
  local path bundle manifest layer ref
  case "$*" in
    "buildx imagetools inspect --format {{.Manifest.Digest}} $image"*)
      [[ $# == 6 ]]; ref=$6
      path=$(registry_ref "$ref")
      if [[ -f $path ]]; then cat -- "$path"; else printf 'ERROR: %s: not found\n' "$ref" >&2; return 1; fi ;;
    'image ls --quiet --filter reference=worker-inspection:'*)
      if [[ -f $daemon/image && $(<"$daemon/image") == "${5#reference=}" ]]; then cat "$daemon/config"; fi ;;
    'image inspect --format {{.Id}} worker-inspection:'*)
      [[ $(<"$daemon/image") == "$5" ]]; cat "$daemon/config" ;;
    'create --pull=never --network=none --read-only --entrypoint /bin/false sha256:'*)
      [[ $# == 7 && $(<"$daemon/config") == "$7" ]]
      printf '%s' "$daemon:$7" | hash > "$daemon/container"
      cat "$daemon/container" ;;
    'container inspect --format {{.Image}} {{len .Mounts}} '*)
      [[ $(<"$daemon/container") == "$5" ]]; printf '%s 0\n' "$(<"$daemon/config")" ;;
    'cp '*':/opt/legion/'*)
      [[ $# == 3 && ${2%%:*} == "$(<"$daemon/container")" ]]
      bundle=${2##*/}
      [[ ${2#*:} == "/opt/legion/$bundle" && ( $bundle == claude-envoy || $bundle == codex-envoy ) ]]
      [[ $3 == "$RUNNER_TEMP"/worker-installed.*/"$bundle"/packages/claude-envoy ]]
      path=$(<"$daemon/layout"); manifest=$(manifest_file "$path")
      layer=$(jq -er '.layers | select(length == 1) | .[0].digest' "$manifest")
      mkdir -- "$3"
      tar --strip-components=3 -xf "$path/blobs/sha256/${layer#sha256:}" -C "$3" "opt/legion/$bundle" ;;
    'rm -v '*) [[ $(<"$daemon/container") == "$3" ]]; rm -- "$daemon/container" ;;
    'image rm worker-inspection:'*)
      [[ $(<"$daemon/image") == "$3" && ! -e $daemon/container ]]
      rm -- "$daemon/image" "$daemon/config" "$daemon/layout"
      rmdir -- "$daemon" ;;
    *) return 2 ;;
  esac
}

release_record() {
  local tag=$1 draft=false prerelease=false published body=''
  if [[ -r $store/releases/$(ordinal "$tag").json ]]; then
    cat "$store/releases/$(ordinal "$tag").json"
    return
  fi
  if [[ ! -f $RELEASES/$tag ]]; then printf 'gh: Not Found (HTTP 404)\n' >&2; return 1; fi
  if [[ -e $RELEASES/$tag.draft ]]; then draft=true; fi
  if [[ -e $RELEASES/$tag.prerelease ]]; then prerelease=true; fi
  if [[ -f $EVENTS.$tag.md ]]; then body=$(<"$EVENTS.$tag.md"); fi
  published=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  jq -cn --arg tag "$tag" --argjson id "$(ordinal "$tag")" --argjson draft "$draft" \
    --argjson prerelease "$prerelease" --arg published "$published" --arg body "$body" '
    {id:$id,tag_name:$tag,draft:$draft,prerelease:$prerelease,published_at:(if $draft then null else $published end),body:$body,assets:[]}'
}

publication_note_digest() (
  local producer="${BASH_SOURCE[0]%/*}/release-registry-image.sh" declarations
  # Load the canonical parser without entering the producer's registry command dispatch.
  declarations=$(awk '
    /^digest_pattern=/ { print; patterns++ }
    /^worker_heading=/ { print; headings++ }
    /^worker_release_digest\(\) \{$/ { printing=1 }
    printing { print }
    printing && /^}$/ { printing=0; functions++ }
    END { if (printing || patterns!=1 || headings!=1 || functions!=1) exit 1 }
  ' "$producer") || return 1
  eval "$declarations"
  worker_release_digest "$1"
)

published_worker_notes_match() {
  local document=$1 payload=$2 source ref digest layout manifest
  source=$(jq -er '.target_commitish | strings | select(test("\\A[0-9a-f]{40}\\z"))' "$document") || return 1
  ref=$(registry_ref "$image:sha-${source:0:12}")
  [[ -f $ref && ! -L $ref ]] || return 1
  digest=$(<"$ref")
  [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || return 1
  layout="$store/layouts/${digest#sha256:}"
  [[ $(image_digest "$layout") == "$digest" ]] || return 1
  manifest=$(manifest_file "$layout") || return 1
  [[ -f $manifest && ! -L $manifest && sha256:$(hash < "$manifest") == "$digest" ]] || return 1
  [[ $(publication_note_digest "$image" < "$payload") == "$digest" ]]
}

release_api() {
  local tag id document payload listing published asset
  case "$*" in
    "api repos/$GITHUB_REPOSITORY") jq -cn --arg repo "$GITHUB_REPOSITORY" '{full_name:$repo,permissions:{push:true}}' ;;
    "api --paginate --slurp $endpoint?per_page=100")
      shopt -s nullglob
      for listing in "$RELEASES"/*; do
        tag=${listing##*/}
        if [[ $tag != *.draft && $tag != *.prerelease ]]; then release_record "$tag"; fi
      done | jq -cs '[.]' ;;
    "api $endpoint/tags/"*)
      tag=${2##*/}; [[ $tag =~ ^[A-Za-z0-9._-]+$ ]]
      document=$(release_record "$tag") || return
      case $# in
        2) printf '%s\n' "$document" ;;
        4) [[ $3 == --jq ]]; jq -r "$4" <<< "$document" ;;
        *) return 2 ;;
      esac ;;
    "api --method POST $endpoint --input "*)
      [[ $# == 6 ]]; payload=$6
      tag=$(jq -er 'select(.draft == true and .prerelease == false and .tag_name == .name) | .tag_name' "$payload")
      [[ $tag =~ ^legion-v[0-9]+\.[0-9]+\.[0-9]+$ && ! -e $RELEASES/$tag ]]
      id=$(ordinal "$tag")
      mkdir -p -- "$store/releases" "$store/assets"
      document="$store/releases/$id.json"
      jq -c --argjson id "$id" --arg url "https://uploads.github.com/$endpoint/$id/assets{?name,label}" \
        '. + {id:$id,upload_url:$url,published_at:null,assets:[]}' "$payload" > "$document"
      touch -- "$RELEASES/$tag" "$RELEASES/$tag.draft"
      cat "$document" ;;
    "api --method PATCH $endpoint/"*' --input '*)
      [[ $# == 6 ]]; id=${4##*/}; payload=$6
      [[ $4 == "$endpoint/$id" && $id =~ ^[1-9][0-9]{0,14}$ ]]
      document="$store/releases/$id.json"
      tag=$(jq -er 'select(.draft == true) | .tag_name' "$document")
      case $(jq -er 'keys | join(",")' "$payload") in
        body) jq -c --slurpfile payload "$payload" '.body=$payload[0].body' "$document" > "$document.next" ;;
        body,draft)
          jq -e '.draft == false' "$payload" >/dev/null
          if ! published_worker_notes_match "$document" "$payload"; then
            printf 'Fixture release notes do not match the immutable published worker manifest.\n' >&2
            return 1
          fi
          published=$(date -u +%Y-%m-%dT%H:%M:%SZ)
          jq -c --slurpfile payload "$payload" --arg published "$published" \
            '.body=$payload[0].body | .draft=false | .published_at=$published' "$document" > "$document.next"
          jq -er '.body' "$document.next" > "$EVENTS.$tag.md"
          rm -- "$RELEASES/$tag.draft"
          mapfile -t asset < <(jq -er '.assets[].name | "assets/" + .' "$document.next")
          record_event assets "$tag" "${asset[@]}"
          record_event release "$tag" ;;
        *) return 2 ;;
      esac
      mv -- "$document.next" "$document"
      cat "$document" ;;
    "api --method GET -H Accept: application/octet-stream $endpoint/assets/"*)
      [[ $# == 6 && ${6} == "$endpoint/assets/${6##*/}" && ${6##*/} =~ ^[1-9][0-9]{0,14}$ ]]
      cat -- "$store/assets/${6##*/}" ;;
    "api $endpoint/"*)
      [[ $# == 2 && $2 == "$endpoint/${2##*/}" && ${2##*/} =~ ^[1-9][0-9]{0,14}$ ]]
      cat -- "$store/releases/${2##*/}.json" ;;
    *) return 2 ;;
  esac
}

upload_api() {
  [[ $# == 16 && $1 == --fail-with-body && $2 == --silent && $3 == --show-error &&
     $4 == --proto && $5 == '=https' && $6 == --max-time && $7 == 120 && $8 == --request && $9 == POST &&
     ${10} == --header && ${11} == "Authorization: Bearer ${GH_TOKEN:?}" && ${12} == --header &&
     ${13} == 'Content-Type: application/octet-stream' && ${14} == --data-binary ]]
  local url=${16} route id name document file=${15#@} digest size asset record
  [[ $url == "https://uploads.github.com/$endpoint/"* ]]
  route=${url#"https://uploads.github.com/$endpoint/"}
  [[ $route =~ ^([1-9][0-9]{0,14})/assets\?name=(SHA256SUMS|legion-[a-z0-9]+-[a-z0-9]+\.tar\.gz)$ ]]
  id=${BASH_REMATCH[1]}; name=${BASH_REMATCH[2]}
  [[ $file == "assets/$name" && -f $file && ! -L $file ]]
  document="$store/releases/$id.json"
  jq -e --arg name "$name" '.draft and all(.assets[]; .name != $name)' "$document" >/dev/null
  digest=$(hash < "$file"); size=$(wc -c < "$file"); asset=$(ordinal "$id/$name")
  cp -- "$file" "$store/assets/$asset"
  record=$(jq -cn --arg name "$name" --arg digest "sha256:$digest" --argjson size "$size" --argjson id "$asset" \
    '{id:$id,name:$name,state:"uploaded",size:$size,digest:$digest}')
  jq -c --argjson record "$record" '.assets += [$record]' "$document" > "$document.next"
  mv -- "$document.next" "$document"
  printf '%s\n' "$record"
}

file_subject() {
  [[ -f $1 && ! -L $1 && -s $1 ]] || return 1
  hash < "$1"
}

oci_subject() {
  local prefix="oci://$image@sha256:"
  [[ $1 == "$prefix"* && ${1#"$prefix"} =~ ^[0-9a-f]{64}$ ]] || return 1
  printf '%s\n' "${1#"$prefix"}"
}

attest() (
  local options=$1 subject digest name directory
  [[ $GITHUB_SHA =~ ^[0-9a-f]{40}$ ]]
  if jq -e 'has("subject-digest")' <<< "$options" >/dev/null; then
    name=$(jq -er 'select(has("subject-path")|not) | ."subject-name"' <<< "$options")
    [[ $name == "$image" ]]
    digest=$(oci_subject "oci://$name@$(jq -er '."subject-digest"' <<< "$options")")
    [[ $(image_digest "$RUNNER_TEMP/worker-oci") == "sha256:$digest" ]]
    [[ $(hash < "$(manifest_file "$RUNNER_TEMP/worker-oci")") == "$digest" ]]
    directory="$store/attestations/$GITHUB_SHA/oci"
    mkdir -p -- "$directory"
    printf '%s\n' "$name" > "$directory/$digest"
  else
    subject=$(jq -er 'select(has("subject-name")|not) | ."subject-path"' <<< "$options")
    case $subject in
      "$RUNNER_TEMP/worker-release-binding.json"|"$RUNNER_TEMP/worker-draft-receipt.json") set -- "$subject" ;;
      'assets/*.tar.gz') shopt -s nullglob; set -- assets/*.tar.gz ;;
      *) return 2 ;;
    esac
    [[ $# -gt 0 ]]
    for subject; do
      name=${subject##*/}
      [[ $name =~ ^(worker-release-binding\.json|worker-draft-receipt\.json|legion-[a-z0-9]+-[a-z0-9]+\.tar\.gz)$ ]]
      digest=$(file_subject "$subject")
      directory="$store/attestations/$GITHUB_SHA/files/$digest"
      mkdir -p -- "$directory"
      printf '%s\n' "$name" > "$directory/$name"
    done
  fi
)

verify() {
  local subject=$1 digest expected= signer= identity= repository= ref= issuer= deny=false format= arg
  shift
  while (($#)); do
    arg=$1; shift
    case $arg in
      --repo) repository=$1; shift ;;
      --cert-identity) identity=$1; shift ;;
      --cert-oidc-issuer) issuer=$1; shift ;;
      --source-digest) expected=$1; shift ;;
      --signer-digest) signer=$1; shift ;;
      --source-ref) ref=$1; shift ;;
      --deny-self-hosted-runners) deny=true ;;
      --format) format=$1; shift ;;
      *) return 2 ;;
    esac
  done
  [[ $repository == "$GITHUB_REPOSITORY" && $expected =~ ^[0-9a-f]{40}$ &&
     ( -z $signer || $signer == "$expected" ) && $ref == refs/heads/main && $deny == true &&
     ( -z $issuer || $issuer == https://token.actions.githubusercontent.com ) &&
     ( $identity == "https://github.com/$repository/.github/workflows/worker-image.yaml@refs/heads/main" ||
       $identity == "$GITHUB_SERVER_URL/$repository/.github/workflows/worker-image.yaml@refs/heads/main" ) ]]
  local directory entry name
  local -a names=()
  if [[ $subject == oci://* ]]; then
    digest=$(oci_subject "$subject") || return 1
    entry="$store/attestations/$expected/oci/$digest"
    [[ -f $entry && $(<"$entry") == "$image" ]] || return 1
    names=("$image")
  else
    digest=$(file_subject "$subject") || return 1
    directory="$store/attestations/$expected/files/$digest"
    [[ -d $directory ]] || return 1
    for entry in "$directory"/*; do
      name=${entry##*/}
      [[ -f $entry && ! -L $entry && $(<"$entry") == "$name" ]] || return 1
      names+=("$name")
    done
  fi
  case $format in
    '') ;;
    json) jq -cn --arg sha "$digest" --args \
      '[{verificationResult:{statement:{subject:[$ARGS.positional[] | {name:.,digest:{sha256:$sha}}]}}}]' -- "${names[@]}" ;;
    *) return 2 ;;
  esac
}

repair_candidate() {
  local source=$1 original=$2 digest config
  [[ $source =~ ^[0-9a-f]{40}$ && $original =~ ^sha256:[0-9a-f]{64}$ ]]
  seed_image "$RUNNER_TEMP/worker.oci.tar" "$source"
  skopeo_fixture copy --all --preserve-digests --digestfile "$RUNNER_TEMP/worker.digest" \
    "oci-archive:$RUNNER_TEMP/worker.oci.tar" "oci:$RUNNER_TEMP/worker-oci"
  digest=$(<"$RUNNER_TEMP/worker.digest")
  [[ $digest =~ ^sha256:[0-9a-f]{64}$ && $digest != "$original" ]]
  skopeo_fixture copy --all --preserve-digests "oci:$RUNNER_TEMP/worker-oci" "docker://$image:sha-${source:0:12}"
  config=$(skopeo_fixture inspect --config "docker://$image@$digest")
  jq -e --arg revision "$source" '.config.Labels["org.opencontainers.image.revision"] == $revision' <<< "$config" >/dev/null
  printf '%s\n' "$digest"
}

repair_held_mismatch() {
  local version=$1 digest=$2
  [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ && $digest =~ ^sha256:[0-9a-f]{64}$ ]]
  skopeo_fixture copy --all --preserve-digests "docker://$image@$digest" "docker://$image:$version"
}

case $operation in
  docker) docker_fixture "$@" ;;
  skopeo) skopeo_fixture "$@" ;;
  gh) release_api "$@" ;;
  upload) upload_api "$@" ;;
  attest) [[ $# == 1 ]]; attest "$1" ;;
  verify) verify "$@" ;;
  repair-candidate) [[ $# == 2 ]]; repair_candidate "$@" ;;
  repair-held-mismatch) [[ $# == 2 ]]; repair_held_mismatch "$@" ;;
  *) exit 2 ;;
esac
