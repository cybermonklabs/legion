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

read_releases() {
  local first=$1 last index query answers
  last=$((first + 100))
  ((last <= ${#versions[@]})) || last=${#versions[@]}
  query='query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {'
  for ((index = first; index < last; index++)); do
    query+=" r$index: release(tagName: \"$prefix${versions[index]}\") { isDraft isPrerelease publishedAt }"
  done
  query+=' } }'
  requests=$((requests + 1)) asked=$last
  gh api graphql -f owner="${repo%%/*}" -f name="${repo#*/}" -f query="$query" \
    > "$work/github-answer" 2> "$work/github-error" || {
    printf 'GitHub did not answer the release lookups of %s%s to %s%s.\n' \
      "$prefix" "${versions[first]}" "$prefix" "${versions[last - 1]}" >&2
    cat "$work/github-error" >&2
    exit 1
  }
  answers=$(jq -r --argjson first "$first" --argjson last "$last" '
    .data.repository as $answers
    | range($first; $last) as $index
    | $answers["r\($index)"]
    | if . == null then "none" elif .isDraft then "draft" elif .isPrerelease then "unpublished" else ("public:" + (.publishedAt // "")) end' \
    "$work/github-answer")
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
    'if .draft == false and .prerelease == false then ("public:" + (.published_at // ""))
     elif .draft == true or .prerelease == true then "unpublished"
     else error("invalid release state") end' 2> "$work/github-error"); then
    [[ $(gh_http_status "$work/github-error") == 404 ]] || { cat "$work/github-error" >&2; exit 1; }
    states[$1]=none
  fi
}

read_release_archive() {
  local assets name file asset id digest actual
  requests=$((requests + 1))
  assets=$(gh api "repos/$repo/releases/tags/$prefix$previous" --jq \
    'if .draft == false and .prerelease == false then .assets else error("not a public release") end') || return 1
  for name in "${npm_packages[@]}"; do
    file=${name#@}
    file=${file//\//-}-$previous.tgz
    asset=$(jq -cer --arg file "$file" '
      if type != "array" then error("invalid release assets") else . end
      | map(select(.name == $file))
      | if length == 0 then "absent"
        elif length == 1 and .[0].state == "uploaded" then .[0]
        else error("incomplete or ambiguous release archive") end' <<< "$assets") || return 1
    [[ $asset != absent ]] || continue
    id=$(jq -r '.id' <<< "$asset")
    [[ $id =~ ^[0-9]+$ ]] || return 1
    requests=$((requests + 1))
    gh api "repos/$repo/releases/assets/$id" -H 'Accept: application/octet-stream' > "$work/previous.tgz" || return 1
    digest=$(jq -r '.digest // empty' <<< "$asset")
    if [[ -n $digest ]]; then
      actual=$(sha256sum < "$work/previous.tgz") || return 1
      [[ $digest == "sha256:${actual%% *}" ]] || return 1
    fi
    tar -xOzf "$work/previous.tgz" package/package.json |
      jq -es --arg name "$name" --arg version "$previous" \
        'length == 1 and .[0].name == $name and .[0].version == $version' >/dev/null || return 1
    archive_args=(--previous-tarball "$work/previous.tgz")
    version_args=()
    return 0
  done
}

npm_listing_may_be_pending() {
  local latest=$1 published age
  [[ $(printf '%s\n' "$latest" "$previous" | sort -V | tail -n 1) == "$previous" ]] || return 1
  published=$(jq -nr --arg at "$published_at" '$at | fromdateiso8601?')
  [[ -n $published ]] || return 1
  age=$(( $(date -u +%s) - published ))
  (( age >= 0 && age < 1800 ))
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

declare -A _npm_versions=()
declare -A _npm_stable=()
_npm_read() {
  local name=$1
  [ -z "${_npm_versions[$name]+set}" ] || return 0
  local raw both ver stable
  if raw=$(npm view --json --prefer-online "$name" versions); then
    both=$(jq -ers '
      if length != 1 then empty else
        (if (.[0] | type) == "array" then .[0]
         elif (.[0] | type) == "string" then [.[0]]
         else null end) as $list
        | if $list == null or ($list | length) == 0 then empty
          elif ($list | all(
              type == "string" and
              (test("[^0-9.a-zA-Z-]") | not) and
              test("^(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$") and
              (if test("-") then
                (split("-") | .[1:] | join("-") | split(".") | all(
                  test("^(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)$")
                ))
              else true end)
            )) | not then empty
          else
            ([$list[] | split("-")[0]]
             | unique
             | sort_by(split(".") | map(tonumber))
             | last) as $base
            | ([$list[] | select(test("-") | not)]
               | if length == 0 then "none"
                 else sort_by(split(".") | map(tonumber)) | last
                 end) as $stable
            | "\($base) \($stable)"
          end
      end
    ' <<< "$raw") || both=''
    ver=${both%% *}
    stable=${both##* }
    if [ -z "$ver" ]; then
      printf 'release-plan.sh: npm returned no valid version for %s; refusing to plan\n' "$name" >&2
      exit 1
    fi
    if ! [[ $ver =~ $semver ]]; then
      printf 'release-plan.sh: npm returned invalid version %s for %s; refusing to plan\n' "$ver" "$name" >&2
      exit 1
    fi
    _npm_versions[$name]=$ver
    _npm_stable[$name]=$stable
  elif jq -es 'length == 1 and .[0].error.code == "E404"' >/dev/null <<< "$raw"; then
    _npm_versions[$name]=E404
    _npm_stable[$name]=E404
  else
    printf 'release-plan.sh: npm lookup failed for %s; refusing to plan without registry state\n' "$name" >&2
    exit 1
  fi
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
if ! $previous_only; then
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
fi
sorted=$(printf '%s\n' "${!tag_objects[@]}" | sort -rV)
versions=() states=() requests=0 asked=0 reached=0
[ -z "$sorted" ] || mapfile -t versions <<< "$sorted"
base='' previous=0.0.0 published_at='' reservation='' highest_merged='' shipped=false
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
    public:*)
      if is_ancestor "$tag_commit" "$commit"; then
        base=$tag_commit previous=$candidate published_at=${states[index]#public:}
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
    *) printf 'Could not determine whether %s is a public release.\n' "$tag" >&2; exit 1 ;;
  esac
done
archive_args=(--published-at "$published_at")
version_args=("$previous")
if ! $previous_only && ! $shipped && [[ -z $content_decision && $previous != 0.0.0 ]] && (( plugin_count && $# == 0 )); then
  read_release_archive || {
    printf 'release-plan.sh: cannot establish prior content from release %s%s\n' "$prefix" "$previous" >&2
    exit 1
  }
fi
printf 'release-plan.sh: %s: github_requests=%s releases_asked=%s releases_reached=%s\n' \
  "$prefix" "$requests" "$asked" "$reached" >&2
if $previous_only; then
  printf '%s\n' "$previous"
  exit 0
fi
if $shipped; then skip_release true; fi
unset GH_TOKEN GITHUB_TOKEN

unreleased="$package/.changes/unreleased"
mkdir -p "$work/.changes/unreleased"
if [ -n "$base" ]; then
  git diff --name-only --diff-filter=A -z "$base" HEAD -- "$unreleased/" > "$work/fragments"
else
  git ls-files -z -- "$unreleased/" > "$work/fragments"
fi
fragment_count=0
while IFS= read -r -d '' path; do
  rel=${path#"$unreleased/"}
  [[ $rel != */* ]] || {
    printf 'Not a Changie fragment: %s\n' "$path" >&2
    exit 1
  }
  [[ $rel == .gitkeep ]] && continue
  [[ $rel == *.yaml ]] || {
    printf 'Not a Changie fragment: %s\n' "$path" >&2
    exit 1
  }
  git show "HEAD:$path" > "$work/.changes/unreleased/$rel"
  fragment_count=$((fragment_count + 1))
done < "$work/fragments"
if [ -z "$content_decision" ] && [ ${#npm_packages[@]} -gt 0 ] && [ "$#" -eq 0 ]; then
  pre_build_args=()
  if [ -n "$pre_build_script" ]; then
    pre_build_args=(--pre-build "$pre_build_script")
  fi
  if [ "$previous" = 0.0.0 ]; then
    npm_published=''
    has_versions=false
    for name in "${npm_packages[@]}"; do
      _npm_read "$name"
      if [ "${_npm_versions[$name]}" = E404 ]; then
        continue
      fi
      has_versions=true
      if [ "${_npm_stable[$name]}" != none ]; then
        npm_published=${_npm_stable[$name]}
      fi
      break
    done
    if ! $has_versions; then
      printf 'release-plan.sh: %s is not on npm and has no prior release; skipping\n' "${npm_packages[0]}" >&2
      skip_release false
    fi
    if [ -n "$npm_published" ]; then
      content_decision=$("$root/release-pack-decision.sh" "${pre_build_args[@]}" "$package" "$npm_published" "${npm_packages[@]}") || {
        printf 'release-plan.sh: pack comparison against npm %s failed for %s\n' "$npm_published" "$package" >&2
        exit 1
      }
      if [ "$content_decision" = unchanged ]; then
        previous=$npm_published
      fi
    else
      content_decision=changed
    fi
  else
    content_decision=$("$root/release-pack-decision.sh" "${archive_args[@]}" "${pre_build_args[@]}" \
      "$package" "${version_args[@]}" "${npm_packages[@]}") || {
      printf 'release-plan.sh: pack comparison failed for %s; cannot establish prior content\n' "$package" >&2
      exit 1
    }
  fi
fi
if [ -n "$content_decision" ] && [ "$content_decision" != changed ] && [ "$content_decision" != unchanged ]; then
  printf 'release-plan.sh: pack decision must be changed or unchanged, got: %s\n' "$content_decision" >&2
  exit 1
fi
if [ "$content_decision" = unchanged ] && [ -n "$highest_merged" ]; then
  content_decision=changed
fi
if [ "$content_decision" = unchanged ] && (( plugin_count )); then
  for name in "${npm_packages[@]}"; do
    _npm_read "$name"
    if [ "${_npm_versions[$name]}" = E404 ]; then
      if [ "$previous" != 0.0.0 ]; then
        printf 'release-plan.sh: %s returned E404 but has prior release %s; refusing to plan\n' "$name" "$previous" >&2
        exit 1
      fi
      continue
    fi
    if [[ ${_npm_stable[$name]} != "$previous" || ${_npm_versions[$name]} != "$previous" ]]; then
      if npm_listing_may_be_pending "${_npm_versions[$name]}"; then continue; fi
      content_decision=changed
      break
    fi
  done
fi
if [ "$content_decision" = unchanged ]; then skip_release false; fi
version=''
if [ "$fragment_count" -gt 0 ] || [ "$#" -gt 0 ]; then
  if [ "$fragment_count" -gt 0 ]; then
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
    _npm_read "$name"
    if [ "${_npm_versions[$name]}" = E404 ]; then
      if [ -n "$content_decision" ]; then
        if [ "$previous" != 0.0.0 ]; then
          printf 'release-plan.sh: %s returned E404 but has prior release %s; refusing to plan\n' "$name" "$previous" >&2
          exit 1
        fi
        printf 'release-plan.sh: %s is not on npm and has no prior release; skipping\n' "$name" >&2
        skip_release false
      fi
      continue
    fi
    latest=${_npm_versions[$name]}
    greatest=$(printf '%s\n' "$version" "$latest" | sort -V | tail -n 1)
    if [ "$greatest" = "$latest" ]; then
      version=${latest%.*}.$((${latest##*.} + 1))
    fi
  done
  while [ -n "${tag_objects[$version]:-}" ]; do
    version=${version%.*}.$((${version##*.} + 1))
  done
fi
has_notes=false
if [ "$fragment_count" -gt 0 ]; then
  {
    printf '## Changelog\n\n'
    (cd "$work" && changie batch "$version" --dry-run)
  } > "$notes"
  has_notes=true
fi
printf 'skip=false\nsuperseded=false\nversion=%s\nprevious=%s\ntag=%s\nnotes=%s\n' \
  "$version" "$previous" "$prefix$version" "$has_notes"
if (( plugin_count )); then printf 'resolved_version=%s\n' "$version"; fi
