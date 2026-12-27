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

bump_args=()
npm_packages=()
worker_inputs=false
while [ "$#" -gt 0 ]; do
  case $1 in
    --npm) npm_packages+=("${2:?npm package name}"); shift 2 ;;
    --patch-path) bump_args+=("$1" "${2:?patch path}"); shift 2 ;;
    --worker-inputs) worker_inputs=true; shift ;;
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

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
if $worker_inputs; then
  tags=$(git tag --sort=-version:refname --list "$prefix*")
else
  tags=$(git tag --merged HEAD --sort=-version:refname --list "$prefix*")
fi
base='' previous=0.0.0
while IFS= read -r tag; do
  candidate=${tag#"$prefix"}
  [[ $candidate =~ $semver ]] || continue
  if visibility=$(gh api "repos/$repo/releases/tags/$tag" --jq \
    'if .draft == false and .prerelease == false then "public"
     elif .draft == true or .prerelease == true then "unpublished"
     else error("invalid release state") end' 2>"$work/github-error"); then
    case "$visibility" in
      public) base="refs/tags/$tag"; previous=$candidate; break ;;
      unpublished) continue ;;
      *) printf 'Could not determine whether %s is a public release.\n' "$tag" >&2; exit 1 ;;
    esac
  elif ! grep -qF '(HTTP 404)' "$work/github-error"; then
    cat "$work/github-error" >&2
    exit 1
  fi
done <<< "$tags"
if $worker_inputs && [ -n "$base" ]; then
  if git merge-base --is-ancestor "$base" HEAD; then
    :
  elif git merge-base --is-ancestor HEAD "$base"; then
    printf 'skip=true\nversion=\nprevious=%s\nnotes=false\n' "$previous"
    exit 0
  else
    printf 'The public worker release %s diverges from %s.\n' "$base" "$(git rev-parse HEAD)" >&2
    exit 1
  fi
fi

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

if $worker_inputs && [ ! -s "$work/fragments" ]; then
  changed=changed=true
  if [ -n "$base" ]; then
    changed=$(worker-release changed "$base" HEAD) || changed=changed=true
  fi
  case "$changed" in
    changed=false)
      printf 'skip=true\nversion=\nprevious=%s\nnotes=false\n' "$previous"
      exit 0 ;;
    changed=true) ;;
    *) printf 'Unknown worker input comparison result: %s\n' "$changed" >&2; exit 1 ;;
  esac
fi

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
if $worker_inputs && [ -z "$version" ]; then
  version=${previous%.*}.$((${previous##*.} + 1))
fi
if [ -z "$version" ]; then
  printf 'skip=true\nversion=\nprevious=%s\nnotes=false\n' "$previous"
  if (( plugin_count )); then printf 'resolved_version=%s\n' "$previous"; fi
  exit 0
fi
[[ $version =~ $semver ]]
commit=$(git rev-parse HEAD)
reserved=$(git tag --points-at "$commit" --sort=-version:refname --list "$prefix*")
while IFS= read -r tag; do
  candidate=${tag#"$prefix"}
  [[ $candidate =~ $semver ]] || continue
  if [[ $candidate != "$previous" && $(printf '%s\n' "$candidate" "$previous" | sort -V | tail -n 1) == "$candidate" ]]; then
    version=$candidate
    npm_packages=()
    break
  fi
done <<< "$reserved"
while IFS= read -r tag; do
  candidate=${tag#"$prefix"}
  [[ $candidate =~ $semver ]] || continue
  if [[ $candidate != "$version" && $(printf '%s\n' "$candidate" "$version" | sort -V | tail -n 1) == "$candidate" ]]; then
    version=${candidate%.*}.$((${candidate##*.} + 1))
  fi
  break
done <<< "$tags"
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
    exit 1
  fi
done
# A historical bare tag can reserve a name but never decides which changes shipped.
while tag_commit=$(git rev-parse --quiet --verify "refs/tags/$prefix$version^{commit}"); do
  [ "$tag_commit" != "$commit" ] || break
  version=${version%.*}.$((${version##*.} + 1))
done
has_notes=false
if [ -s "$work/fragments" ]; then
  {
    printf '## Changelog\n\n'
    (cd "$work" && changie batch "$version" --dry-run)
  } > "$notes"
  has_notes=true
fi
printf 'skip=false\nversion=%s\nprevious=%s\ntag=%s\nnotes=%s\n' "$version" "$previous" "$prefix$version" "$has_notes"
if (( plugin_count )); then printf 'resolved_version=%s\n' "$version"; fi
