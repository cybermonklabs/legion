#!/usr/bin/env bash
set -euo pipefail

published_at=''
release_window=''
previous_tarball=''
pre_build_script=''

while [ "$#" -gt 0 ]; do
  case $1 in
    --published-at) published_at=$2; shift 2 ;;
    --release-window) release_window=${2:?seconds npm may take to list a published release}; shift 2 ;;
    --previous-tarball) previous_tarball=${2:?path to previous tarball}; shift 2 ;;
    --pre-build) pre_build_script=${2:?path to pre-build script}; shift 2 ;;
    *) break ;;
  esac
done

package_dir=${1:?package directory}
shift

if [ -n "$previous_tarball" ]; then
  previous=0.0.1
  npm_names=("$@")
else
  previous=${1:?previous version or 0.0.0}
  shift
  npm_names=("$@")
fi

if [ ${#npm_names[@]} -eq 0 ]; then
  echo "release-pack-decision.sh: at least one npm package name is required" >&2
  exit 2
fi

if [[ -n $published_at && ! $release_window =~ ^[1-9][0-9]*$ ]]; then
  echo "release-pack-decision.sh: --published-at needs --release-window <seconds>" >&2
  exit 2
fi

semver='^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
if [ -z "$previous_tarball" ]; then
  if [ "$previous" = "0.0.0" ]; then
    echo changed
    exit 0
  fi
  if ! [[ $previous =~ $semver ]]; then
    echo "release-pack-decision.sh: previous version '$previous' is not X.Y.Z" >&2
    exit 2
  fi
fi

work=$(TMPDIR=/tmp mktemp -d)
trap 'rm -rf -- "$work"' EXIT

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
source_root=${RELEASE_SOURCE_ROOT:-$root}

stamp() {
  local target=$1; shift
  (
    tmp=$(mktemp "${target}.XXXXXX")
    trap 'rm -f "$tmp"' EXIT
    jq "$@" "$target" > "$tmp"
    chmod --reference="$target" "$tmp"
    mv "$tmp" "$target"
  )
}

hash_tarball() {
  local tgz=$1 extract files_file
  extract="$work/extract-$$-$RANDOM"
  rm -rf "$extract"
  mkdir -p "$extract"
  if ! tar -xpzf "$tgz" -C "$extract" 2>/dev/null && ! tar -xpf "$tgz" -C "$extract"; then
    printf 'release-pack-decision.sh: cannot extract %s\n' "$tgz" >&2
    return 1
  fi
  if [ -z "$(ls -A "$extract")" ]; then
    printf 'release-pack-decision.sh: archive %s extracted to an empty directory\n' "$tgz" >&2
    return 1
  fi
  cd "$extract" || {
    printf 'release-pack-decision.sh: cannot enter %s\n' "$extract" >&2
    return 1
  }
  files_file="$work/files-$$-$RANDOM"
  if ! find . -type f -print0 | sort -z > "$files_file"; then
    printf 'release-pack-decision.sh: find failed in %s\n' "$extract" >&2
    return 1
  fi
  if [ ! -s "$files_file" ]; then
    printf 'release-pack-decision.sh: no files found in %s\n' "$extract" >&2
    return 1
  fi
  local hash_data="$work/hash-data-$$-$RANDOM"
  if ! xargs -0 sha256sum < "$files_file" > "$hash_data"; then
    printf 'release-pack-decision.sh: sha256sum failed in %s\n' "$extract" >&2
    return 1
  fi
  if ! xargs -0 stat -c '%a %n' < "$files_file" >> "$hash_data"; then
    printf 'release-pack-decision.sh: stat failed in %s\n' "$extract" >&2
    return 1
  fi
  local links_file="$work/links-$$-$RANDOM"
  if ! find . -type l -print0 | sort -z > "$links_file"; then
    printf 'release-pack-decision.sh: find links failed in %s\n' "$extract" >&2
    return 1
  fi
  if [ -s "$links_file" ]; then
    local link
    while IFS= read -r -d '' link; do
      printf '%s\0' "$link" >> "$hash_data"
      if ! readlink -z -- "$link" >> "$hash_data"; then
        printf 'release-pack-decision.sh: readlink failed on %s in %s\n' "$link" "$extract" >&2
        return 1
      fi
    done < "$links_file"
  fi
  sha256sum < "$hash_data" | awk '{print $1}'
}

if [ -n "$previous_tarball" ]; then
  prev_extract="$work/prev-version"
  mkdir -p "$prev_extract"
  if tar -xzf "$previous_tarball" -C "$prev_extract" 2>/dev/null; then
    prev_manifest="$prev_extract/package/package.json"
    if [ -f "$prev_manifest" ]; then
      prev_version=$(jq -r '.version // empty' "$prev_manifest" 2>/dev/null) || true
      if [ -n "$prev_version" ] && [[ $prev_version =~ $semver ]]; then
        previous=$prev_version
      fi
    fi
  fi
  rm -rf "$prev_extract"
fi

isolated="$work/isolated"
mkdir -p "$isolated"
if [[ "$package_dir" = /* ]]; then
  cp -a "$package_dir/." "$isolated/"
  iso_pkg="$isolated"
else
  python3 -c '
import shutil, sys
shutil.copytree(sys.argv[1], sys.argv[2], symlinks=True, dirs_exist_ok=True,
                ignore=shutil.ignore_patterns(".git", "node_modules"))
' "$source_root" "$isolated"
  if [ -n "${LEGION_LAZY_BUN_CHECKOUT_INSTALL:-}" ] || [ -n "${LEGION_LAZY_BUN_CHECKOUT_TOOL:-}" ]; then
    : "${LEGION_LAZY_BUN_CHECKOUT_INSTALL:?bun_checkout_lazy: LEGION_LAZY_BUN_CHECKOUT_INSTALL is not set}"
    : "${LEGION_LAZY_BUN_CHECKOUT_TOOL:?bun_checkout_lazy: LEGION_LAZY_BUN_CHECKOUT_TOOL is not set}"
    bash "$LEGION_LAZY_BUN_CHECKOUT_TOOL" publish "$LEGION_LAZY_BUN_CHECKOUT_INSTALL" "$isolated" >&2
  else
    (cd "$isolated" && bun install --frozen-lockfile --ignore-scripts) >&2
  fi
  iso_pkg="$isolated/$package_dir"
fi

iso_manifest="$iso_pkg/package.json"
if [ -f "$iso_manifest" ]; then
  if [[ "$package_dir" != /* ]]; then
    url=$("$root/.github/scripts/repo-paths.sh" repository_url)
    stamp "$iso_manifest" --arg v "$previous" --arg u "$url" \
      '.version = $v | .repository.url = $u'
  else
    stamp "$iso_manifest" --arg v "$previous" '.version = $v'
  fi
  for host in "$iso_pkg/.codex-plugin/plugin.json" \
              "$iso_pkg/.claude-plugin/plugin.json" \
              "$iso_pkg/.omp-plugin/plugin.json"; do
    [ -f "$host" ] || continue
    stamp "$host" --arg v "$previous" '.version = $v'
  done
fi

staging="$work/staging"
mkdir -p "$staging"
pack_dir="$iso_pkg"

if [ -n "$pre_build_script" ] && [[ "$pre_build_script" != /* ]]; then
  pre_build_script="$root/$pre_build_script"
fi
if [ -n "$pre_build_script" ]; then
  if [[ "$package_dir" = /* ]]; then
    if ! bash "$pre_build_script" "$isolated" "." "$staging" "$previous" >&2; then
      printf 'release-pack-decision.sh: pre-build script failed\n' >&2
      exit 1
    fi
  else
    if ! bash "$pre_build_script" "$isolated" "$package_dir" "$staging" "$previous" >&2; then
      printf 'release-pack-decision.sh: pre-build script failed\n' >&2
      exit 1
    fi
  fi
  if [ -d "$staging/pack-from" ]; then
    pack_dir="$staging/pack-from"
  fi
fi

head_dest="$work/head"
mkdir -p "$head_dest"

if ! pack_output=$(cd "$pack_dir" && bun pm pack --destination "$head_dest" 2>&1); then
  printf 'release-pack-decision.sh: bun pm pack failed in %s\n%s\n' "$pack_dir" "$pack_output" >&2
  exit 1
fi
head_tgz=("$head_dest"/*.tgz)
if [ ! -f "${head_tgz[0]}" ]; then
  echo "release-pack-decision.sh: bun pm pack produced no tarball" >&2
  exit 1
fi

head_hash=$(hash_tarball "${head_tgz[0]}")

prev_dest="$work/prev"
mkdir -p "$prev_dest"
if [ -n "$previous_tarball" ]; then
  cp "$previous_tarball" "$prev_dest/"
else
  downloaded=false
  readonly retry_interval=30
  published=$(jq -nr --arg at "$published_at" '$at | fromdateiso8601?')
  while true; do
    missing=true
    errors=()
    for name in "${npm_names[@]}"; do
      attempt=$(mktemp -d "$work/download.XXXXXX")
      if output=$(npm pack "$name@$previous" --pack-destination "$attempt" --prefer-online 2>&1); then
        prev_dest=$attempt
        downloaded=true
        break
      fi
      errors+=("release-pack-decision.sh: could not download $name@$previous" "$output")
      grep -Eq '^npm (error|ERR!) code (E404|ETARGET)$' <<< "$output" || missing=false
    done
    if $downloaded || ! $missing || [[ -z $published ]]; then break; fi
    now=$(date -u +%s)
    age=$((now - published))
    if (( age < 0 || age >= release_window )); then break; fi
    delay=$((release_window - age))
    if (( delay > retry_interval )); then delay=$retry_interval; fi
    printf 'release-pack-decision.sh: npm has no archive yet for %s@%s. Retrying in %s seconds.\n' "${npm_names[0]}" "$previous" "$delay" >&2
    sleep "$delay"
  done
  if ! $downloaded; then
    printf '%s\n' "${errors[@]}" >&2
    exit 1
  fi
fi
prev_tgz=("$prev_dest"/*.tgz)
if [ ! -f "${prev_tgz[0]}" ]; then
  printf 'release-pack-decision.sh: no previous tarball for %s\n' "${npm_names[0]}" >&2
  exit 1
fi
prev_hash=$(hash_tarball "${prev_tgz[0]}")

if [ "$head_hash" = "$prev_hash" ]; then
  echo unchanged
else
  echo changed
fi
