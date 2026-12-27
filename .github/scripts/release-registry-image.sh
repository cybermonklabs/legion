#!/usr/bin/env bash
set -euo pipefail

errors=$(mktemp)
trap 'rm -f -- "$errors"' EXIT
digest_pattern='^sha256:[0-9a-f]{64}$'

inspect_digest() {
  local ref=$1 digest
  if digest=$(docker buildx imagetools inspect --format '{{.Manifest.Digest}}' "$ref" 2>"$errors"); then
    if [[ ! $digest =~ $digest_pattern ]]; then
      printf 'Registry returned an invalid digest for %s.\n' "$ref" >&2
      return 1
    fi
    printf '%s\n' "$digest"
  elif [ "$(tail -n 1 "$errors")" != "ERROR: $ref: not found" ]; then
    cat "$errors" >&2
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

verify_image() {
  local ref=$1 digest=$2 signer=$3 source=$4
  gh attestation verify "oci://${ref%:*}@$digest" --repo "$GITHUB_REPOSITORY" \
    --cert-identity "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY/.github/workflows/$signer@refs/heads/main" \
    --source-ref refs/heads/main --source-digest "$source" --deny-self-hosted-runners >&2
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
  jq -er --arg image "$image" --arg digest_pattern "$digest_pattern" '
    (.body // "" | split("\n")) as $lines
    | [range($lines | length)
       | select($lines[.] | test("^[ \t]*#{1,6}[ \t]+Worker image([ \t]+#*)?[ \t]*$"; "i"))] as $headings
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

complete_worker() {
  local image=${1:?worker image repository} version=${2:?Legion version} expected=${3:-}
  local number='(0|[1-9][0-9]*)'
  if [[ $# -gt 3 || ! $version =~ ^$number\.$number\.$number$ ||
        $image == -* || $image == *@* || ${image##*/} == *:* || $image == *[[:space:]]* ||
        ( $# -eq 3 && ! $expected =~ $digest_pattern ) ]]; then
    printf 'Usage: release-registry-image.sh --complete-worker IMAGE VERSION [EXPECTED_DIGEST]\n' >&2
    return 1
  fi

  local tag="legion-v$version" ref="$image:$version"
  local held release published refs source source_ref verified
  held=$(inspect_digest "$ref") || return 1
  if [ -n "$held" ]; then
    [ -n "$expected" ] || return 0
    require_digest "$ref" "$held" "$expected" || return 1
  fi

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

  if ! published=$(worker_release_digest "$image" <<< "$release") ||
    [[ -z $published && -n $expected ]]; then
    printf 'Release %s must contain one valid Worker image section for %s.\n' "$tag" "$image" >&2
    return 1
  fi
  if [ -z "$published" ]; then
    printf 'Release %s has no Worker image section. Skipping the registry alias.\n' "$tag"
    return 0
  fi
  require_digest "Release $tag" "$published" "$expected" || return 1

  local tag_ref="refs/tags/$tag"
  refs=$(git ls-remote origin "$tag_ref" "$tag_ref^{}") || return 1
  source=$(awk -v ref="$tag_ref" '
    $2 == ref { tag = $1 }
    $2 == ref "^{}" { peeled = $1 }
    END { if (tag) print (peeled ? peeled : tag) }
  ' <<< "$refs") || return 1
  if [[ ! $source =~ ^[0-9a-f]{40}$ || ( -n $expected && $source != "$GITHUB_SHA" ) ]]; then
    printf 'Git tag %s does not identify the expected release commit.\n' "$tag" >&2
    return 1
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
  if ! jq -e --args '
    .assets as $assets
    | all($ARGS.positional[]; . as $name
      | any($assets[]; .name == $name and .state == "uploaded" and (.size | type == "number" and . > 0)))
  ' "${assets[@]}" <<< "$release" >/dev/null; then
    printf 'Release %s is missing one or more required assets.\n' "$tag" >&2
    return 1
  fi

  if [ -n "$held" ]; then
    verify_image "$ref" "$held" worker-image.yaml "$source"
    return
  fi
  source_ref="$image:sha-${source::12}"
  verified=$(GITHUB_SHA="$source" inspect_image "$source_ref" worker-image.yaml "$published") || return 1
  if [ -z "$verified" ]; then
    printf 'Release %s requires the missing commit image %s.\n' "$tag" "$source_ref" >&2
    return 1
  fi
  skopeo copy --all --preserve-digests "docker://$image@$published" "docker://$ref"
}

if [ "${1:-}" = --complete-worker ]; then
  complete_worker "${@:2}"
else
  inspect_image "$@"
fi
