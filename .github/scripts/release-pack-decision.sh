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

hash_tarball() {
  local tgz=$1 extract="$work/extract-$$-$RANDOM" manifest stripped rc=0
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
  {
    while IFS= read -r -d '' manifest; do
      stripped=$(jq 'del(.version, .repository)' "$manifest") || {
        printf 'release-pack-decision.sh: cannot parse %s\n' "$manifest" >&2
        return 1
      }
      printf '%s  %s\n' "$(printf '%s\n' "$stripped" | sha256sum | awk '{print $1}')" "$manifest"
    done < <(find "$extract" -not -type l \( -name package.json -o -name plugin.json \) -print0)
    cd "$extract"
    find . -type f -not -name package.json -not -name plugin.json -print0 | sort -z | xargs -0 sha256sum
    find . -type f -print0 | sort -z | xargs -0 stat -c '%a %n'
    find . -type l -print0 | sort -z | xargs -0 -I{} sh -c 'printf "%s -> %s\n" "$1" "$(readlink "$1")"' _ {}
  } | sha256sum | awk '{print $1}'
}

staging="$work/staging"
mkdir -p "$staging"
pack_dir="$package_dir"

had_dist=$( [ -d "$package_dir/dist" ] && echo true || echo false )
had_legion=$( [ -d "$package_dir/legion" ] && echo true || echo false )
saved_manifest=""

if [ -n "$pre_build_script" ]; then
  manifest="$package_dir/package.json"
  if [ -f "$manifest" ]; then
    saved_manifest="$work/package.json.saved"
    cp "$manifest" "$saved_manifest"
  fi
  if $had_dist; then
    cp -r "$package_dir/dist" "$work/dist.saved"
  fi
  if $had_legion; then
    cp -r "$package_dir/legion" "$work/legion.saved"
  fi
  restore_checkout() {
    if [ -n "$saved_manifest" ] && [ -f "$saved_manifest" ]; then
      mv "$saved_manifest" "$manifest"
    fi
    if $had_dist; then
      rm -rf "$package_dir/dist"
      mv "$work/dist.saved" "$package_dir/dist"
    elif [ -d "$package_dir/dist" ]; then
      rm -rf "$package_dir/dist"
    fi
    if $had_legion; then
      rm -rf "$package_dir/legion"
      mv "$work/legion.saved" "$package_dir/legion"
    elif [ -d "$package_dir/legion" ]; then
      rm -rf "$package_dir/legion"
    fi
  }
  if ! bash "$pre_build_script" "$package_dir" "$staging" "$previous" >&2; then
    printf 'release-pack-decision.sh: pre-build script failed\n' >&2
    restore_checkout
    exit 1
  fi
  if [ -d "$staging/pack-from" ]; then
    pack_dir="$staging/pack-from"
  fi
fi

head_dest="$work/head"
mkdir -p "$head_dest"
pack_manifest="$pack_dir/package.json"
saved_pack_manifest=""
if [ -f "$pack_manifest" ] && [ "$pack_dir" = "$package_dir" ] && [ -z "$saved_manifest" ]; then
  extensions=$(jq -c '.omp.extensions // empty' "$pack_manifest")
  if [ -n "$extensions" ] && ! jq -e '.omp.extensions | all(startswith("dist/"))' "$pack_manifest" >/dev/null 2>&1; then
    saved_pack_manifest="$work/pack-manifest.saved"
    cp "$pack_manifest" "$saved_pack_manifest"
    jq '.omp.extensions = [.omp.extensions[] | capture("(?<stem>[^/]+)\\.[^.]+$").stem | "dist/\(.).js"]' \
      "$pack_manifest" > "$pack_manifest.tmp" && mv "$pack_manifest.tmp" "$pack_manifest"
  fi
elif [ -f "$pack_manifest" ] && [ "$pack_dir" = "$package_dir" ] && [ -n "$saved_manifest" ]; then
  extensions=$(jq -c '.omp.extensions // empty' "$pack_manifest")
  if [ -n "$extensions" ] && ! jq -e '.omp.extensions | all(startswith("dist/"))' "$pack_manifest" >/dev/null 2>&1; then
    jq '.omp.extensions = [.omp.extensions[] | capture("(?<stem>[^/]+)\\.[^.]+$").stem | "dist/\(.).js"]' \
      "$pack_manifest" > "$pack_manifest.tmp" && mv "$pack_manifest.tmp" "$pack_manifest"
  fi
fi

pack_failed=false
if ! pack_output=$(cd "$pack_dir" && bun pm pack --destination "$head_dest" 2>&1); then
  pack_failed=true
fi

if [ -n "$pre_build_script" ]; then
  restore_checkout
elif [ -n "$saved_pack_manifest" ]; then
  mv "$saved_pack_manifest" "$pack_manifest"
fi

if $pack_failed; then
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
