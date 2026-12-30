#!/usr/bin/env bash
set -euo pipefail

paths_only=false
if [ "${1:-}" = --print-paths ]; then
  paths_only=true
  shift
else
  prefix=${1:?tag prefix}
  package=${2:?package directory}
  notes=${3:?absolute path to release notes}
  shift 3
  [[ $prefix =~ ^[A-Za-z0-9._-]+$ && $notes == /* ]]
fi

content_decision=''
pre_build_script=''
bump_args=()
npm_packages=()
while [ "$#" -gt 0 ]; do
  case $1 in
    --npm) npm_packages+=("${2:?npm package name}"); shift 2 ;;
    --patch-path) bump_args+=("$1" "${2:?patch path}"); shift 2 ;;
    --content-decision) content_decision=${2:?changed or unchanged}; shift 2 ;;
    --pre-build) pre_build_script=${2:?pre-build script}; shift 2 ;;
    --) shift; break ;;
    *) echo "Unknown option $1 before -- in release-plan.sh" >&2; exit 2 ;;
  esac
done
if $paths_only; then
  if [ "$#" -gt 0 ]; then printf '%s\0' "$@"; fi
  exit 0
fi
plugin_count=${#npm_packages[@]}
repo=${GITHUB_REPOSITORY:?repository}
root=$(dirname -- "${BASH_SOURCE[0]}")
number='(0|[1-9][0-9]*)'
semver="^$number\\.$number\\.$number$"

is_ancestor() {
  local status=0
  git merge-base --is-ancestor "$1" "$2" || status=$?
  [ "$status" -le 1 ] || exit "$status"
  return "$status"
}

gh_http_status() {
  local err pattern='^gh: .* \(HTTP ([0-9]{3})\)$'
  err=$(<"$1")
  if [[ $err != *$'\n'* && $err =~ $pattern ]]; then
    printf '%s\n' "${BASH_REMATCH[1]}"
  fi
}

skip_release() {
  local superseded=$1
  printf 'skip=true\nsuperseded=%s\nversion=\nprevious=%s\nnotes=false\n' "$superseded" "$previous"
  if (( plugin_count )); then
    if [ "$superseded" = true ]; then
      printf 'resolved_version=\n'
    else
      printf 'resolved_version=%s\n' "$previous"
    fi
  fi
  exit 0
}

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
commit=$(git rev-parse --verify 'HEAD^{commit}')
# A historical bare tag can reserve a name but never decides which changes shipped.
remote_tags=$(git ls-remote --tags --refs origin "refs/tags/$prefix*")
declare -A tag_objects=()
while IFS=$'\t' read -r object ref; do
  [[ $ref == "refs/tags/$prefix"* ]] || continue
  candidate=${ref#"refs/tags/$prefix"}
  [[ $candidate =~ $semver ]] || continue
  tag_objects[$candidate]=$object
done <<< "$remote_tags"
package_parent=${package%/*}
package_leaf=${package##*/}
if ! git rev-parse --verify "HEAD:$package" >/dev/null 2>&1; then
  if ! parent_entries=$(git ls-tree --name-only "HEAD:$package_parent" 2>/dev/null); then
    printf 'release-plan.sh: cannot read tree at HEAD:%s; refusing to guess whether %s exists\n' "$package_parent" "$package" >&2
    exit 1
  fi
  if printf '%s\n' "$parent_entries" | grep -qxF "$package_leaf"; then
    printf 'release-plan.sh: HEAD:%s is listed but unreadable; tree may be corrupt\n' "$package" >&2
    exit 1
  fi
  if (( ${#tag_objects[@]} )); then
    printf 'release-plan.sh: %s is missing but %s* tags exist; this package was released before\n' "$package" "$prefix" >&2
    exit 1
  fi
  printf 'release-plan.sh: %s does not exist at HEAD; skipping plan\n' "$package" >&2
  previous=0.0.0
  skip_release false
fi
versions=$(printf '%s\n' "${!tag_objects[@]}" | sort -rV)
base='' previous=0.0.0 reservation='' highest_merged='' shipped=false
for candidate in $versions; do
  tag=$prefix$candidate object=${tag_objects[$candidate]}
  if ! tag_commit=$(git rev-parse --quiet --verify "$object^{commit}"); then
    git fetch -q --no-tags --no-write-fetch-head origin "$object"
    tag_commit=$(git rev-parse --verify "$object^{commit}")
  fi
  if visibility=$(gh api "repos/$repo/releases/tags/$tag" --jq \
    'if .draft == false and .prerelease == false then "public"
     elif .draft == true or .prerelease == true then "unpublished"
     else error("invalid release state") end' 2>"$work/github-error"); then
    case "$visibility" in
      public)
        if is_ancestor "$tag_commit" "$commit"; then
          base=$tag_commit previous=$candidate
          break
        elif is_ancestor "$commit" "$tag_commit"; then
          shipped=true
        fi
        ;;
      unpublished)
        if [ -z "$highest_merged" ] && is_ancestor "$tag_commit" "$commit"; then
          highest_merged=$candidate
        fi
        continue ;;
      *) printf 'Could not determine whether %s is a public release.\n' "$tag" >&2; exit 1 ;;
    esac
  elif [[ $(gh_http_status "$work/github-error") == 404 ]]; then
    if [ "$tag_commit" = "$commit" ] && [ -z "$reservation" ]; then
      reservation=$candidate
    fi
    if [ -z "$highest_merged" ] && is_ancestor "$tag_commit" "$commit"; then
      highest_merged=$candidate
    fi
  else
    cat "$work/github-error" >&2
    exit 1
  fi
done
if $shipped; then skip_release true; fi
# The tag lookup above is the only consumer of the GitHub token in this
# script.  Clear it so operator-selected package code (prebuild hooks,
# prepack scripts) cannot read it.
unset GH_TOKEN GITHUB_TOKEN

unreleased="$package/.changes/unreleased"
mkdir -p "$work/.changes/unreleased"
if [ -n "$base" ]; then
  git diff --name-only --diff-filter=A -z "$base" HEAD -- "$unreleased/" > "$work/fragments"
else
  git ls-files -z -- "$unreleased/" > "$work/fragments"
fi
while IFS= read -r -d '' path; do
  [[ $path == "$unreleased/"*.yaml && ${path#"$unreleased/"} != */* ]] || {
    printf 'Not a Changie fragment: %s\n' "$path" >&2
    exit 1
  }
  git show "HEAD:$path" > "$work/.changes/unreleased/${path##*/}"
done < "$work/fragments"
if [ -z "$content_decision" ] && [ ${#npm_packages[@]} -gt 0 ] && [ "$#" -eq 0 ]; then
  pre_build_args=()
  if [ -n "$pre_build_script" ]; then
    pre_build_args=(--pre-build "$pre_build_script")
  fi
  if [ "$previous" = 0.0.0 ]; then
    # Look up the registry to decide whether this is a first release or a
    # manual publication without a tag.  A genuine E404 means the package
    # is not on npm: skip immediately without a second query.  A non-E404
    # failure (ETIMEDOUT, auth, network) is not safe to infer from: refuse
    # the plan so the caller sees the error instead of a silent reservation.
    npm_published=''
    for name in "${npm_packages[@]}"; do
      if npm_result=$(npm view --json --prefer-online "$name" version); then
        npm_published=$(jq -er 'strings' <<< "$npm_result") || true
        if [ -n "$npm_published" ]; then break; fi
      elif jq -e '.error.code == "E404"' >/dev/null <<< "$npm_result"; then
        printf 'release-plan.sh: %s is not on npm and has no prior release; skipping\n' "$name" >&2
        skip_release false
      else
        printf 'release-plan.sh: npm lookup failed for %s; refusing to plan without registry state\n' "$name" >&2
        exit 1
      fi
    done
    if [ -z "$npm_published" ]; then
      printf 'release-plan.sh: npm returned no valid version for %s; refusing to plan\n' "${npm_packages[0]}" >&2
      exit 1
    fi
    # Compare against the published archive.  release-pack-decision.sh
    # validates the version format, downloads the archive and runs the
    # hash comparison.  A download failure exits non-zero.
    content_decision=$("$root/release-pack-decision.sh" "${pre_build_args[@]}" "$package" "$npm_published" "${npm_packages[@]}") || {
      printf 'release-plan.sh: pack comparison against npm %s failed for %s\n' "$npm_published" "$package" >&2
      exit 1
    }
    if [ "$content_decision" = unchanged ]; then
      previous=$npm_published
    fi
  else
    content_decision=$("$root/release-pack-decision.sh" "${pre_build_args[@]}" "$package" "$previous" "${npm_packages[@]}") || {
      printf 'release-plan.sh: pack comparison failed for %s; cannot establish prior content\n' "$package" >&2
      exit 1
    }
  fi
fi
if [ -n "$content_decision" ] && [ "$content_decision" != changed ] && [ "$content_decision" != unchanged ]; then
  printf 'release-plan.sh: pack decision must be changed or unchanged, got: %s\n' "$content_decision" >&2
  exit 1
fi
if [ "$content_decision" = unchanged ]; then skip_release false; fi
version=''
if [ -s "$work/fragments" ] || [ "$#" -gt 0 ]; then
  if [ -s "$work/fragments" ]; then
    git show "HEAD:$package/.changie.yaml" > "$work/.changie.yaml"
    version_ext=$(sed -n 's/^versionExt:[[:space:]]*//p' "$work/.changie.yaml")
    : "${version_ext:=md}"
    touch "$work/.changes/$previous.$version_ext"
    version=$(cd "$work" && changie next auto)
  fi
  if [ "$#" -gt 0 ]; then
    conventional=$base
    if [ -n "$conventional" ]; then conventional+=..HEAD; else conventional=HEAD; fi
    bumped=$("$root/release-bump.sh" "$previous" "$conventional" "${bump_args[@]}" -- "$@")
    if [[ $bumped =~ $semver ]]; then
      version=$(printf '%s\n' "$version" "$bumped" | sort -V | tail -n 1)
    fi
  fi
fi
if [ -z "$version" ] && [ "$content_decision" = changed ]; then
  version=${previous%.*}.$((${previous##*.} + 1))
fi
if [ -z "$version" ]; then skip_release false; fi
[[ $version =~ $semver ]]
if [ -n "$reservation" ]; then
  version=$reservation
else
  if [ -n "$highest_merged" ] &&
    [[ $highest_merged != "$version" && $(printf '%s\n' "$highest_merged" "$version" | sort -V | tail -n 1) == "$highest_merged" ]]; then
    version=${highest_merged%.*}.$((${highest_merged##*.} + 1))
  fi
  # An interrupted publish may reserve an npm version without publishing a GitHub
  # release. Leave the notes boundary alone, but never assign that version to new bytes.
  for name in "${npm_packages[@]}"; do
    if latest=$(npm view --json --prefer-online "$name" version); then
      latest=$(jq -er 'strings' <<< "$latest")
      [[ $latest =~ $semver ]]
      greatest=$(printf '%s\n' "$version" "$latest" | sort -V | tail -n 1)
      if [ "$greatest" = "$latest" ]; then
        version=${latest%.*}.$((${latest##*.} + 1))
      fi
    elif jq -e '.error.code == "E404"' >/dev/null <<< "$latest"; then
      if [ -n "$content_decision" ]; then
        if [ "$previous" != 0.0.0 ]; then
          printf 'release-plan.sh: %s returned E404 but has prior release %s; refusing to plan\n' "$name" "$previous" >&2
          exit 1
        fi
        printf 'release-plan.sh: %s is not on npm and has no prior release; skipping\n' "$name" >&2
        skip_release false
      fi
    else
      printf 'Could not read npm version for %s.\n' "$name" >&2
      exit 1
    fi
  done
  while [ -n "${tag_objects[$version]:-}" ]; do
    version=${version%.*}.$((${version##*.} + 1))
  done
fi
has_notes=false
if [ -s "$work/fragments" ]; then
  {
    printf '## Changelog\n\n'
    (cd "$work" && changie batch "$version" --dry-run)
  } > "$notes"
  has_notes=true
fi
printf 'skip=false\nsuperseded=false\nversion=%s\nprevious=%s\ntag=%s\nnotes=%s\n' \
  "$version" "$previous" "$prefix$version" "$has_notes"
if (( plugin_count )); then printf 'resolved_version=%s\n' "$version"; fi
