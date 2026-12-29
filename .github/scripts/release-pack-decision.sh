#!/usr/bin/env bash
set -euo pipefail

previous_tarball=''
pre_build_script=''

while [ "$#" -gt 0 ]; do
  case $1 in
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

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)

hash_tarball() {
  local tgz=$1 extract files_file
  extract="$work/extract-$$-$RANDOM"
  rm -rf "$extract"
  mkdir -p "$extract"
  if ! tar -xzf "$tgz" -C "$extract" 2>/dev/null && ! tar -xf "$tgz" -C "$extract"; then
    printf 'release-pack-decision.sh: cannot extract %s\n' "$tgz" >&2
    return 1
  fi
  if [ -z "$(ls -A "$extract")" ]; then
    printf 'release-pack-decision.sh: archive %s extracted to an empty directory\n' "$tgz" >&2
    return 1
  fi
  cd "$extract"
  files_file="$work/files-$$-$RANDOM"
  if ! find . -type f -print0 | sort -z > "$files_file"; then
    printf 'release-pack-decision.sh: find failed in %s\n' "$extract" >&2
    return 1
  fi
  if [ ! -s "$files_file" ]; then
    printf 'release-pack-decision.sh: no files found in %s\n' "$extract" >&2
    return 1
  fi
  {
    xargs -0 sha256sum < "$files_file"
    xargs -0 stat -c '%a %n' < "$files_file"
    find . -type l -print0 | sort -z | xargs -0 -r -I{} sh -c 'printf "%s -> %s\n" "$1" "$(readlink "$1")"' _ {}
  } | sha256sum | awk '{print $1}'
}

staging="$work/staging"
mkdir -p "$staging"

if [[ "$package_dir" = /* ]]; then
  # Absolute path (standalone test packages): no repo to isolate.
  # Copy the package directory itself so prepack hooks cannot mutate it.
  pack_dir="$work/pack-copy"
  cp -a "$package_dir" "$pack_dir"
  if [ -n "$pre_build_script" ]; then
    if ! bash "$pre_build_script" "$pack_dir" "." "$staging" "$previous" >&2; then
      printf 'release-pack-decision.sh: pre-build script failed\n' >&2
      exit 1
    fi
    if [ -d "$staging/pack-from" ]; then
      pack_dir="$staging/pack-from"
    fi
  fi
else
  # Relative path (CI): isolate the entire repo via hardlinked copy.
  isolated="$work/isolated"
  cp -al "$root" "$isolated"
  # Replace hardlinked node_modules with symlinks to the originals.
  find "$isolated" -maxdepth 3 -type d -name node_modules -exec rm -rf {} + 2>/dev/null || true
  find "$root" -maxdepth 3 -type d -name node_modules | while IFS= read -r nm; do
    rel=${nm#"$root/"}
    mkdir -p "$(dirname "$isolated/$rel")"
    ln -s "$nm" "$isolated/$rel"
  done
  rm -rf "$isolated/.git"
  # Stamp version and repository.url so the head tarball carries the
  # same metadata as the npm tarball we compare it against.
  iso_manifest="$isolated/$package_dir/package.json"
  if [ -f "$iso_manifest" ]; then
    url=$("$root/.github/scripts/repo-paths.sh" repository_url)
    jq --arg v "$previous" --arg u "$url" \
      '.version = $v | .repository.url = $u' \
      "$iso_manifest" > "$iso_manifest.tmp"
    mv "$iso_manifest.tmp" "$iso_manifest"
    for host in "$isolated/$package_dir/.codex-plugin/plugin.json" \
                "$isolated/$package_dir/.claude-plugin/plugin.json" \
                "$isolated/$package_dir/.omp-plugin/plugin.json"; do
      [ -f "$host" ] || continue
      jq --arg v "$previous" '.version = $v' "$host" > "$host.tmp"
      mv "$host.tmp" "$host"
    done
  fi
  pack_dir="$isolated/$package_dir"
  if [ -n "$pre_build_script" ]; then
    if ! bash "$pre_build_script" "$isolated" "$package_dir" "$staging" "$previous" >&2; then
      printf 'release-pack-decision.sh: pre-build script failed\n' >&2
      exit 1
    fi
    if [ -d "$staging/pack-from" ]; then
      pack_dir="$staging/pack-from"
    fi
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
  download_error=""
  for name in "${npm_names[@]}"; do
    if output=$(npm pack "$name@$previous" --pack-destination "$prev_dest" 2>&1); then
      downloaded=true
      break
    fi
    download_error="$output"
  done
  if ! $downloaded; then
    printf 'release-pack-decision.sh: could not download %s@%s\n%s\n' "${npm_names[0]}" "$previous" "$download_error" >&2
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
