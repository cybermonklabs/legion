#!/usr/bin/env bash
set -euo pipefail

refuse() {
  printf '%s\n' "$1" >&2
  exit "${2:-1}"
}

gh_http_status() {
  local err pattern='^gh: .* \(HTTP ([0-9]{3})\)$'
  err=$(<"$1")
  if [[ $err != *$'\n'* && $err =~ $pattern ]]; then
    printf '%s\n' "${BASH_REMATCH[1]}"
  fi
}

reserve=false
if [ "${1:-}" = --reserve ]; then
  reserve=true
  shift
fi
draft=false
if [ "${1:-}" = --worker-draft ]; then
  [[ $reserve == false ]] || refuse 'Reserve the tag before creating a draft.'
  draft=true
  shift
fi
[[ ${1:-} != -* ]] || refuse "Unknown option: $1"
tag=${1:?release tag}
repo=${GITHUB_REPOSITORY:?repository}
sha=${GITHUB_SHA:?source commit}
[[ $tag =~ ^[a-zA-Z0-9._-]+$ && $sha =~ ^[0-9a-f]{40}$ ]] ||
  refuse 'The release tag or the source commit is malformed.'
number='(0|[1-9][0-9]*)'
semver="$number\\.$number\\.$number"
automatic_tag="^(legion|legion-envoy|pi-envoy|pi-legion|pi-dispatch|claude-envoy|codex-envoy|pi-cipher|claude-code-cipher|codex-cipher|claude-code-dispatch|codex-dispatch|envoy-infra)-v$semver$"
provider_tag="^envoy-infra-aws-v$semver-infra8591\\.[1-9][0-9]*$"
provider=false
if [[ $tag =~ $provider_tag ]]; then
  provider=true
elif ! [[ $tag =~ $automatic_tag ]]; then
  refuse "Tag $tag belongs to no release family."
fi
if $draft && [[ $tag != legion-v* ]]; then refuse 'Only Legion releases use this draft path.'; fi
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
script_dir=$(dirname -- "${BASH_SOURCE[0]}")

read_tag() {
  local wrong_source=${1:-1}
  local ref="refs/tags/$tag" records identity
  records=$(git ls-remote --tags origin "$ref" "$ref^{}" |
    "$script_dir/release-current-source.sh" --tag-records "$ref") ||
    refuse "Reading tag $tag from origin failed."
  identity=$(jq -r --arg ref "$ref" '(.[$ref] // []) | @tsv' <<< "$records")
  tag_object=''
  commit=''
  [ -n "$identity" ] || return 0
  IFS=$'\t' read -r tag_object commit <<< "$identity"
  [ "$commit" = "$sha" ] || refuse "Tag $tag already refers to $commit, not $sha." "$wrong_source"
}

recheck_tag() {
  local before=$tag_object
  read_tag
  [[ $tag_object == "$before" ]] || refuse "Reservation $tag changed before publication."
}

workflow_tree() {
  local entries
  entries=$(gh api "repos/$repo/contents/.github" --method GET -f "ref=$1") ||
    refuse "Reading .github at $1 failed."
  jq -er '
    [.[] | select(.path == ".github/workflows" and .type == "dir") | .sha]
    | if length == 1 then .[0] else error("expected one workflow directory") end
    | strings | select(test("^[0-9a-f]{40}$"))' <<< "$entries" ||
    refuse "GitHub returned no workflow tree at $1."
}

if $reserve; then
  object_file=
  if [[ $# == 3 && $2 == --object-file && $3 == /* && -f $3 && ! -L $3 ]]; then
    object_file=$3
  elif [[ $# != 1 ]]; then
    refuse 'Reserve exactly one tag, optionally recording its object in an existing file.'
  fi
  wrong_source=1
  # The planner can continue other families after a proved Legion tag collision.
  if [[ $tag == legion-v* ]]; then wrong_source=4; fi
  read_tag "$wrong_source"
  if [ -z "$commit" ]; then
    if [[ $tag == legion-v* && ${CHECKED_TIP+x} ]]; then
      script_dir=$(dirname -- "${BASH_SOURCE[0]}")
      current=$("$script_dir/release-worker-tip.sh") ||
        refuse 'The worker input proof could not be rechecked before reservation.' 5
      if [[ $current != true ]]; then
        echo state=worker-deferred
        exit 0
      fi
    fi
    status=201
    if ! response=$(gh api "repos/$repo/git/refs" --method POST -f "ref=refs/tags/$tag" -f "sha=$sha" \
      2>"$work/github-error"); then
      cat "$work/github-error" >&2
      status=$(gh_http_status "$work/github-error")
    fi
    case $status in
      201) read_tag ;;
      403 | 422) read_tag "$wrong_source" ;;
      *) refuse "Reserving tag $tag failed." ;;
    esac
    if [ "$status" = 201 ]; then
      jq -e --arg ref "refs/tags/$tag" --arg sha "$sha" \
        '.ref == $ref and .object.type == "commit" and .object.sha == $sha' \
        >/dev/null <<< "$response" || refuse "GitHub returned no created tag $tag at $sha."
    fi
    if [ -z "$commit" ]; then
      # The shared planner can continue other families after this exact Listener refusal.
      if [ "$status" = 422 ] && [[ $tag == legion-envoy-v* ]]; then
        refuse "Origin has no tag $tag after the reservation request." 3
      fi
      [ "$status" = 403 ] || refuse "Origin has no tag $tag after the reservation request."
      main=$(gh api "repos/$repo/git/ref/heads/main") || refuse 'Reading current main failed.'
      main=$(jq -er '
        select(.ref == "refs/heads/main" and .object.type == "commit")
        | .object.sha | strings | select(test("^[0-9a-f]{40}$"))' <<< "$main") ||
        refuse 'GitHub returned no commit for current main.'
      source_tree=$(workflow_tree "$sha")
      main_tree=$(workflow_tree "$main")
      [ "$source_tree" != "$main_tree" ] ||
        refuse "GitHub refused tag $tag, and .github/workflows is the same at $sha and at main $main."
      if $provider; then
        refuse "GitHub refused tag $tag because workflow files on main changed after $sha. Nothing was reserved. Check the AWS provider workflow for the push that changed those files. That push can retry the reservation from its own commit."
      fi
      printf 'Deferred tag %s: .github/workflows differs between %s and main %s.\n' "$tag" "$sha" "$main" >&2
      echo state=deferred
      exit 0
    fi
  fi
  if [[ ${status:-} == 201 && $tag_object != "$sha" ]]; then
    refuse "The newly created tag $tag changed before its reservation was recorded."
  fi
  if [ -n "$object_file" ]; then printf '%s\n' "$tag_object" > "$object_file"; fi
  echo state=reserved
  exit 0
fi

notes=${2:?notes file}
shift 2
if $provider; then
  for asset in "$@"; do
    name=${asset##*/}
    [[ $name =~ ^[A-Za-z0-9._-]+$ && $name != SHA256SUMS && -f $asset && ! -L $asset ]]
  done
fi
read_tag
[ -n "$commit" ] || refuse "Tag $tag is missing from origin. Publication needs the tag reserved before the build."
package=false
case $tag in
  pi-envoy-v*|pi-legion-v*|pi-dispatch-v*|claude-envoy-v*|codex-envoy-v*|pi-cipher-v*|claude-code-cipher-v*|codex-cipher-v*|claude-code-dispatch-v*|codex-dispatch-v*)
    package=true
    [[ $tag_object == "${PACKAGE_TAG_OBJECT:?frozen release reservation object}" ]] ||
      refuse "Reservation $tag changed before publication."
    [[ $# == 1 && -f $1 && ! -L $1 && -s $1 && $1 == *.tgz ]] ||
      refuse "Expected one packed archive for $tag."
    package_name=${1##*/}
    package_sum=$(sha256sum < "$1")
    package_sum=${package_sum%% *}
    if [[ $tag == pi-dispatch-v* && $package_sum != "${PACKAGE_DIGEST:?frozen package digest}" ]]; then
      refuse "The archive for $tag differs from its build."
    fi ;;
  legion-envoy-v*|envoy-infra-v*)
    [[ $tag_object == "${PACKAGE_TAG_OBJECT:?frozen release reservation object}" ]] ||
      refuse "Reservation $tag changed before creation." ;;
esac

package_identity() {
  jq -ser --arg tag "$tag" --arg name "$package_name" --arg hash "sha256:$package_sum" '
    def valid_id: numbers | select(. > 0 and . <= 9007199254740991 and . == floor);
    select(length == 1) | .[0] |
    select(.tag_name == $tag and .draft == false and .prerelease == false and (.assets | type == "array")) |
    (.id | valid_id) as $release | .assets as $assets |
    [$assets[] | select(.name == $name)] | select(length == 1) | .[0] |
    select(.state == "uploaded" and (.digest == null or .digest == $hash)) |
    (.id | valid_id) as $asset |
    select([$assets[] | select(.id == $asset)] | length == 1) |
    [$release, $asset] | @tsv
  ' <<< "$1"
}

# A download can finish after its asset was removed or replaced. Check that
# the same public release still lists that asset before rechecking the tag.
verify_package() {
  local before id actual listing after
  before=$(package_identity "$1") || refuse "Release $tag has no unique completed asset for $package_name."
  id=${before##*$'\t'}
  actual=$(gh api "repos/$repo/releases/assets/$id" -H 'Accept: application/octet-stream' | sha256sum) ||
    refuse "Reading $package_name from release $tag failed."
  [[ ${actual%% *} == "$package_sum" ]] || refuse "Release $tag has different bytes for $package_name."
  listing=$(gh api "repos/$repo/releases/tags/$tag") || refuse "Reading release $tag after download failed."
  after=$(package_identity "$listing") || refuse "Release $tag lost its completed asset for $package_name."
  [[ $after == "$before" ]] || refuse "Release $tag or its asset $package_name changed during download."
  recheck_tag
}

write_sums() {
  local asset sum
  for asset in "$@"; do
    sum=$(sha256sum < "$asset")
    printf '%s  %s\n' "${sum%% *}" "${asset##*/}"
  done > "$work/SHA256SUMS"
}

if release=$(gh api "repos/$repo/releases/tags/$tag" 2>"$work/github-error"); then
  if $package; then
    verify_package "$release"
    printf 'Release %s is already published.\n' "$tag"
    exit 0
  fi
  if [[ $tag == legion-v* ]] && ! jq -e '.prerelease == false' <<< "$release" >/dev/null; then
    refuse "Release $tag is a prerelease or has an unknown stability status."
  fi
  if jq -e '.draft == false and (.assets | type == "array")' <<< "$release" >/dev/null; then
    missing=() held=() patterns=()
    for asset in "$@"; do
      name=${asset##*/}
      if jq -e --arg name "$name" 'any(.assets[]; .name == $name)' <<< "$release" >/dev/null; then
        held+=("$work/held/$name")
        patterns+=(--pattern "$name")
      else
        missing+=("$asset")
      fi
    done
    if $provider; then
      sums=()
      if jq -e 'any(.assets[]; .name == "SHA256SUMS")' <<< "$release" >/dev/null; then
        if [ "${#missing[@]}" -gt 0 ]; then
          gh release download --repo "$repo" "$tag" --dir "$work/held" --pattern SHA256SUMS
          for asset in "${missing[@]}"; do
            name=${asset##*/}
            sum=$(sha256sum < "$asset")
            listed=$(awk -v n="$name" '$2 == n { print $1 }' "$work/held/SHA256SUMS")
            if [ "$listed" != "${sum%% *}" ]; then
              printf 'Release %s has a different or missing checksum for %s; no assets were uploaded.\n' "$tag" "$name" >&2
              exit 1
            fi
          done
        fi
      else
        # The existing build record includes elapsed times and may differ from the rebuilt record.
        # Hash the published bytes, not a local rebuild, when adding the first checksum file.
        if [ "${#patterns[@]}" -gt 0 ]; then
          gh release download --repo "$repo" "$tag" --dir "$work/held" "${patterns[@]}"
        fi
        write_sums "${held[@]}" "${missing[@]}"
        sums=("$work/SHA256SUMS")
      fi
      if [ "${#missing[@]}" -gt 0 ] || [ "${#sums[@]}" -gt 0 ]; then
        if [ "${#missing[@]}" -gt 0 ]; then
          recheck_tag
          gh release upload --repo "$repo" "$tag" "${missing[@]}"
        fi
        if [ "${#sums[@]}" -gt 0 ]; then
          recheck_tag
          gh release upload --repo "$repo" "$tag" "${sums[@]}"
        fi
        exit 0
      fi
    elif [ "${#missing[@]}" -gt 0 ]; then
      printf 'Release %s is public but lacks %s; it was not changed.\n' "$tag" "${missing[0]##*/}" >&2
      exit 1
    fi
    printf 'Release %s is already published.\n' "$tag"
    exit 0
  fi
  refuse "Release $tag is a draft or has no asset list."
fi
if [[ $(gh_http_status "$work/github-error") != 404 ]]; then
  cat "$work/github-error" >&2
  exit 1
fi
if $provider; then
  write_sums "$@"
  set -- "$@" "$work/SHA256SUMS"
fi
if $package; then
  "$script_dir/release-current-source.sh" --package-release-absent "$tag"
elif [[ $tag == legion-v* ]]; then
  state=$("$script_dir/release-current-source.sh" --legion-release-state "$tag")
  [[ $state == missing ]] || refuse "Release $tag changed before creation."
  if [[ -v WORKER_RELEASE_KEY || -n ${WORKER_TAG_OBJECT:-} ]]; then
    : "${WORKER_TAG_OBJECT:?worker reservation object}"
    tag_object=$("$script_dir/release-registry-image.sh" --worker-reservation "${tag#legion-v}")
    [[ $tag_object == "$WORKER_TAG_OBJECT" ]] || refuse "Reservation $tag changed before creation."
    if [[ -v WORKER_RELEASE_KEY ]]; then
      : "${WORKER_RELEASE_KEY:?worker release input key}" "${PLAN:?frozen release plan}"
      notice=()
      baseline=$(jq -er --arg object "$WORKER_TAG_OBJECT" '
        .legion | select(.tag_object == $object) | (.notice_baseline // "") | strings
      ' <<< "$PLAN") || refuse "Release $tag has no matching frozen plan."
      if [[ -n $baseline ]]; then
        notice=(--worker-notice-baseline "${PREVIOUS:?previous Legion version}" "$baseline")
      fi
      [[ $("$script_dir/release-current-source.sh" legion-v --tag "$tag" --tag-object "$WORKER_TAG_OBJECT" \
        --worker-release-key "$WORKER_RELEASE_KEY" "${notice[@]}") == current=true ]] ||
        refuse "Release $tag is no longer current before creation."
    fi
    [[ $("$script_dir/release-worker-tip.sh") == true ]] ||
      refuse 'The worker proof no longer matches main before release creation.'
  fi
fi
if [[ -v PACKAGE_TAG_OBJECT || $tag == legion-envoy-v* || $tag == envoy-infra-v* ]]; then
  case $tag in
    legion-envoy-v*|envoy-infra-v*|pi-envoy-v*|pi-legion-v*|pi-dispatch-v*|claude-envoy-v*|codex-envoy-v*|pi-cipher-v*|claude-code-cipher-v*|codex-cipher-v*|claude-code-dispatch-v*|codex-dispatch-v*) ;;
    *) refuse 'Expected a versioned package release tag.' ;;
  esac
  test "$("$script_dir/release-current-source.sh" "${tag%-v*}-v" --tag "$tag" \
    --tag-object "$PACKAGE_TAG_OBJECT" --shared-freshness)" = current=true ||
    refuse "Release $tag is no longer current before creation."
else
  recheck_tag
fi
if $draft; then
  "$script_dir/release-worker-draft.sh" begin "$tag" "$notes" "$@"
else
  gh release create "$tag" --repo "$repo" --verify-tag --title "$tag" --notes-file "$notes" "$@"
  if $package; then
    release=$(gh api "repos/$repo/releases/tags/$tag") || refuse "Reading the created release $tag failed."
    verify_package "$release"
  fi
fi
