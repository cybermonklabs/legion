#!/usr/bin/env bash
set -euo pipefail

refuse() {
  printf '%s\n' "$1" >&2
  exit 1
}

gh_http_status() {
  local err pattern='^gh: .* \(HTTP ([0-9]{3})\)$'
  err=$(<"$1")
  if [[ $err != *$'\n'* && $err =~ $pattern ]]; then
    printf '%s\n' "${BASH_REMATCH[1]}"
  fi
}

reserve=false
classify_only=false
notes_family=
expected_notes_digest=
notes_present=
if [ "${1:-}" = --classify-automatic-tag ]; then
  [ "$#" -eq 2 ] || refuse 'Supply exactly one tag to classify.'
  classify_only=true
  shift
elif [ "${1:-}" = --reserve ]; then
  reserve=true
  shift
elif [ "${1:-}" = --notes-digest ]; then
  [ "$#" -ge 6 ] || refuse 'Supply a release family, planned notes digest and flag, tag and notes file.'
  notes_family=$2
  expected_notes_digest=$3
  notes_present=$4
  shift 4
fi
[[ ${1:-} != -* ]] || refuse "Unknown option: $1"
tag=${1:?release tag}
if ! $classify_only; then
  repo=${GITHUB_REPOSITORY:?repository}
  sha=${GITHUB_SHA:?source commit}
  [[ $tag =~ ^[a-zA-Z0-9._-]+$ && $sha =~ ^[0-9a-f]{40}$ ]] ||
    refuse 'The release tag or the source commit is malformed.'
fi
number='(0|[1-9][0-9]*)'
semver="$number\\.$number\\.$number"
automatic_tag="^((legion|legion-envoy|pi-envoy|pi-legion|pi-dispatch|claude-envoy|envoy-infra)-v)$semver$"
provider_tag="^envoy-infra-aws-v$semver-infra8591\\.[1-9][0-9]*$"
provider=false
if [[ $tag =~ $provider_tag ]]; then
  provider=true
elif [[ $tag =~ $automatic_tag ]]; then
  tag_prefix=${BASH_REMATCH[1]}
  tag_family=${BASH_REMATCH[2]//-/_}
else
  refuse "Tag $tag belongs to no release family."
fi
if $classify_only; then
  if $provider; then
    refuse "Tag $tag uses the provider release path."
  fi
  printf '%s\t%s\n' "$tag_family" "$tag_prefix"
  exit 0
fi
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

read_tag() {
  local rows object ref direct='' peeled=''
  rows=$(git ls-remote origin "refs/tags/$tag" "refs/tags/$tag^{}") ||
    refuse "Reading tag $tag from origin failed."
  while IFS=$'\t' read -r object ref; do
    case $ref in
      "refs/tags/$tag") direct=$object ;;
      "refs/tags/$tag^{}") peeled=$object ;;
    esac
  done <<< "$rows"
  commit=${peeled:-$direct}
  [ -n "$commit" ] || return 0
  [[ $direct =~ ^[0-9a-f]{40}$ ]] || refuse "Origin returned no exact record of tag $tag."
  [ "$commit" = "$sha" ] || refuse "Tag $tag already refers to $commit, not $sha."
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
  [ "$#" -eq 1 ] || refuse 'Reserve exactly one tag.'
  read_tag
  if [ -z "$commit" ]; then
    status=201
    if ! response=$(gh api "repos/$repo/git/refs" --method POST -f "ref=refs/tags/$tag" -f "sha=$sha" \
      2>"$work/github-error"); then
      cat "$work/github-error" >&2
      status=$(gh_http_status "$work/github-error")
    fi
    case $status in
      201 | 403 | 422) read_tag ;;
      *) refuse "Reserving tag $tag failed." ;;
    esac
    if [ "$status" = 201 ]; then
      jq -e --arg ref "refs/tags/$tag" --arg sha "$sha" \
        '.ref == $ref and .object.type == "commit" and .object.sha == $sha' \
        >/dev/null <<< "$response" || refuse "GitHub returned no created tag $tag at $sha."
    fi
    if [ -z "$commit" ]; then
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
        refuse "GitHub refused tag $tag because workflow files on main changed after $sha. Nothing was reserved. To release this provider version, push a change to main under packages/envoy/infra/aws-provider/, .github/envoy-infra-targets.json or .github/workflows/aws-provider.yaml."
      fi
      printf 'Deferred tag %s: .github/workflows differs between %s and main %s.\n' "$tag" "$sha" "$main" >&2
      echo state=deferred
      exit 0
    fi
  fi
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
else
  [[ $notes_family == "$tag_family" && $expected_notes_digest =~ ^[0-9a-f]{64}$ ]] ||
    refuse "Release family $tag_family needs its expected release notes SHA-256."
  case $notes_present in
    true | false) ;;
    *) refuse "Release family $tag_family needs its planned notes flag." ;;
  esac
  cp -- "$notes" "$work/release-notes.md" ||
    refuse "Reading release notes for $tag_family failed."
  notes=$work/release-notes.md
  if [ "$notes_present" = true ] && [ ! -s "$notes" ]; then
    refuse "Planned release notes for $tag_family are empty."
  fi
  actual_notes_digest=$(sha256sum < "$notes")
  actual_notes_digest=${actual_notes_digest%% *}
  [ "$actual_notes_digest" = "$expected_notes_digest" ] ||
    refuse "Release notes SHA-256 mismatch for $tag_family: expected $expected_notes_digest, got $actual_notes_digest."
  before=() after=()
  if [ "${1:-}" = --prepend-notes ]; then
    [ "$#" -ge 2 ] || refuse "Release family $tag_family needs a notes prefix file."
    before=("$2")
    shift 2
  fi
  if [ "${1:-}" = --append-notes ]; then
    [ "$#" -ge 2 ] || refuse "Release family $tag_family needs a notes suffix file."
    after=("$2")
    shift 2
  fi
  for asset in "$@"; do
    [[ $asset != -* ]] || refuse "Release family $tag_family received an option in its asset arguments."
  done
  if [ "${#before[@]}" -gt 0 ] || [ "${#after[@]}" -gt 0 ]; then
    cat -- "${before[@]}" "$notes" "${after[@]}" > "$work/final-notes.md" ||
      refuse "Assembling release notes for $tag_family failed."
    notes=$work/final-notes.md
  fi
fi
read_tag
[ -n "$commit" ] || refuse "Tag $tag is missing from origin. Publication needs the tag reserved before the build."
script_dir=$(dirname -- "${BASH_SOURCE[0]}")

scan() {
  env -u GH_TOKEN -u GITHUB_TOKEN "$script_dir/release-push.sh" scan-release "$tag" "$notes" "$@"
}

write_sums() {
  local asset sum
  for asset in "$@"; do
    sum=$(sha256sum < "$asset")
    printf '%s  %s\n' "${sum%% *}" "${asset##*/}"
  done > "$work/SHA256SUMS"
}

if release=$(gh api "repos/$repo/releases/tags/$tag" 2>"$work/github-error"); then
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
        scan "${missing[@]}" "${sums[@]}"
        if [ "${#missing[@]}" -gt 0 ]; then
          gh release upload --repo "$repo" "$tag" "${missing[@]}"
        fi
        if [ "${#sums[@]}" -gt 0 ]; then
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
scan "$@"
gh release create "$tag" --repo "$repo" --verify-tag --title "$tag" --notes-file "$notes" "$@"
