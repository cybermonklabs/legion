#!/usr/bin/env bash
set -euo pipefail

paths_only=false
previous_only=false
if [ "${1:-}" = --previous-only ]; then
  previous_only=true
  prefix=${2:?tag prefix}
  [[ $# -eq 2 && $prefix =~ ^[A-Za-z0-9._-]+$ ]]
  shift 2
elif [ "${1:-}" = --print-paths ]; then
  paths_only=true
  shift
else
  prefix=${1:?tag prefix}
  package=${2:?package directory}
  notes=${3:?absolute path to release notes}
  shift 3
  [[ $prefix =~ ^[A-Za-z0-9._-]+$ && $notes == /* ]]
fi

bump_args=()
npm_packages=()
while [ "$#" -gt 0 ]; do
  case $1 in
    --npm) npm_packages+=("${2:?npm package name}"); shift 2 ;;
    --patch-path) bump_args+=("$1" "${2:?patch path}"); shift 2 ;;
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

read_releases() {
  local first=$1 last index query failed=0 answers
  last=$((first + 100))
  ((last <= ${#versions[@]})) || last=${#versions[@]}
  query='query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {'
  for ((index = first; index < last; index++)); do
    query+=" r$index: release(tagName: \"$prefix${versions[index]}\") { isDraft isPrerelease }"
  done
  query+=' } }'
  requests=$((requests + 1)) asked=$last
  gh api graphql -f owner="${repo%%/*}" -f name="${repo#*/}" -f query="$query" \
    > "$work/github-answer" 2> "$work/github-error" || failed=1
  if ! answers=$(jq -er --argjson first "$first" --argjson last "$last" --argjson failed "$failed" '
    [range($first; $last) | "r\(.)"] as $asked
    | (.errors // []) as $errors
    | ($errors | map(.path[1]? // empty | strings)) as $refused
    | if (.data.repository | type) != "object" or ($errors | type) != "array"
        or ($failed == 1) != ($errors != []) or ($refused | length) != ($errors | length)
        or ($refused - $asked) != [] then
        error("not an answer to these lookups")
      else .data.repository as $answers
      | $asked[] as $alias
      | $answers[$alias] as $release
      | if any($refused[]; . == $alias) then "error"
        elif ($answers | has($alias) | not) then "invalid"
        elif $release == null then "none"
        elif ($release | type) != "object" or ($release.isDraft | type) != "boolean"
          or ($release.isPrerelease | type) != "boolean" then "invalid"
        elif $release.isDraft then "draft"
        elif $release.isPrerelease then "unpublished"
        else "public" end
      end' "$work/github-answer" 2> /dev/null); then
    printf 'GitHub did not answer the release lookups of %s%s to %s%s.\n' \
      "$prefix" "${versions[first]}" "$prefix" "${versions[last - 1]}" >&2
    cat "$work/github-error" >&2
    exit 1
  fi
  mapfile -t -O "$first" states <<< "$answers"
}

gh_http_status() {
  local err pattern='^gh: .* \(HTTP ([0-9]{3})\)$'
  err=$(<"$1")
  if [[ $err != *$'\n'* && $err =~ $pattern ]]; then
    printf '%s\n' "${BASH_REMATCH[1]}"
  fi
}

read_release() {
  requests=$((requests + 1))
  if ! states[$1]=$(gh api "repos/$repo/releases/tags/$2" --jq \
    'if .draft == false and .prerelease == false then "public"
     elif .draft == true or .prerelease == true then "unpublished"
     else error("invalid release state") end' 2> "$work/github-error"); then
    [[ $(gh_http_status "$work/github-error") == 404 ]] || { cat "$work/github-error" >&2; exit 1; }
    states[$1]=none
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
sorted=$(printf '%s\n' "${!tag_objects[@]}" | sort -rV)
versions=() states=() requests=0 asked=0 reached=0
[ -z "$sorted" ] || mapfile -t versions <<< "$sorted"
base='' previous=0.0.0 reservation='' highest_merged='' shipped=false
for ((index = 0; index < ${#versions[@]}; index++)); do
  reached=$((index + 1))
  candidate=${versions[index]}
  tag=$prefix$candidate object=${tag_objects[$candidate]}
  if ! tag_commit=$(git rev-parse --quiet --verify "$object^{commit}"); then
    git fetch -q --no-tags --no-write-fetch-head origin "$object"
    tag_commit=$(git rev-parse --verify "$object^{commit}")
  fi
  ((index < asked)) || read_releases "$index"
  [ "${states[index]}" != draft ] || read_release "$index" "$tag"
  case ${states[index]} in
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
      ;;
    none)
      if [ "$tag_commit" = "$commit" ] && [ -z "$reservation" ]; then
        reservation=$candidate
      fi
      if [ -z "$highest_merged" ] && is_ancestor "$tag_commit" "$commit"; then
        highest_merged=$candidate
      fi
      ;;
    error)
      printf 'GitHub could not answer the release lookup of %s:\n' "$tag" >&2
      jq -r --arg alias "r$index" '.errors[] | select(.path[1] == $alias) | .message' "$work/github-answer" >&2
      exit 1 ;;
    *) printf 'Could not determine whether %s is a public release.\n' "$tag" >&2; exit 1 ;;
  esac
done
printf 'release-plan.sh: %s: github_requests=%s releases_asked=%s releases_reached=%s\n' \
  "$prefix" "$requests" "$asked" "$reached" >&2
if $previous_only; then
  printf '%s\n' "$previous"
  exit 0
fi
if $shipped; then skip_release true; fi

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

version=''
if [ -s "$work/fragments" ] || [ "$#" -gt 0 ]; then
  if [ -s "$work/fragments" ]; then
    git show "HEAD:$package/.changie.yaml" > "$work/.changie.yaml"
    touch "$work/.changes/$previous.md"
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
    elif ! jq -e '.error.code == "E404"' >/dev/null <<< "$latest"; then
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
