#!/usr/bin/env bash
set -euo pipefail

provider=false reserve=false
case ${1:-} in
  --provider) provider=true; shift ;;
  --reserve) reserve=true; shift ;;
esac
tag=${1:?release tag}
repo=${GITHUB_REPOSITORY:?repository}
sha=${GITHUB_SHA:?source commit}
[[ $tag =~ ^[a-zA-Z0-9._-]+$ && $sha =~ ^[0-9a-f]{40}$ ]]

refs=$(git ls-remote origin "refs/tags/$tag" "refs/tags/$tag^{}")
if [ -n "$refs" ]; then
  commit=$(awk '$2 ~ /\^\{\}$/ { peeled=$1 } NR == 1 { first=$1 } END { print (peeled ? peeled : first) }' <<< "$refs")
  if [ "$commit" != "$sha" ]; then
    printf 'Tag %s already refers to %s, not %s.\n' "$tag" "$commit" "$sha" >&2
    exit 1
  fi
fi

reserve_tag() {
  if [ -z "$refs" ]; then
    gh api "repos/$repo/git/refs" --method POST -f "ref=refs/tags/$tag" -f "sha=$sha" >/dev/null
  fi
}

if $reserve; then
  [ "$#" -eq 1 ]
  [[ $tag =~ ^(legion(-envoy)?|pi-envoy|pi-legion|claude-envoy)-v[0-9]+\.[0-9]+\.[0-9]+$ ]]
  reserve_tag
  exit 0
fi

notes=${2:?notes file}
shift 2
if $provider; then
  [[ $tag =~ ^envoy-infra-aws-v[0-9]+\.[0-9]+\.[0-9]+-infra8591\.[0-9]+$ ]]
  for asset in "$@"; do
    name=${asset##*/}
    [[ $name =~ ^[A-Za-z0-9._-]+$ && $name != SHA256SUMS && -f $asset && ! -L $asset ]]
  done
fi
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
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
  if jq -e '.draft == false and (.assets | type == "array")' <<< "$release" >/dev/null && [ -n "$refs" ]; then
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
  printf 'Release %s has no matching published tag.\n' "$tag" >&2
  exit 1
fi
if ! grep -qF '(HTTP 404)' "$work/github-error"; then
  cat "$work/github-error" >&2
  exit 1
fi
if $provider; then
  write_sums "$@"
  set -- "$@" "$work/SHA256SUMS"
fi
scan "$@"
reserve_tag
gh release create "$tag" --repo "$repo" --verify-tag --target "$sha" --title "$tag" --notes-file "$notes" "$@"
