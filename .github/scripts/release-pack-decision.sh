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

# Force temp outside the repo so cp -a never recurses into it.
work=$(TMPDIR=/tmp mktemp -d)
trap 'rm -rf -- "$work"' EXIT

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
# When this script runs from a sparse checkout that holds only scripts, the
# source tree is elsewhere.  RELEASE_SOURCE_ROOT overrides the tree that is
# copied and packed; $root still locates helper scripts.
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

# For --previous-tarball, read the version from the archive root
# manifest so the isolated copy is stamped to the same value.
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

# Create an isolated copy of the source tree so prebuilds and prepack
# hooks cannot mutate the checked-out working tree.  Tar with
# --hard-dereference stores hard-linked files as independent copies so
# in-place writes in the isolated tree never alias the original.
# Excludes .git and node_modules to keep the copy fast; node_modules
# is installed from the lockfile so workspace symlinks resolve within
# the isolated tree (symlinking the original tree's node_modules back
# causes bun build to see workspace packages from two distinct
# realpaths and duplicate their code in every bundle).
isolated="$work/isolated"
mkdir -p "$isolated"
if [[ "$package_dir" = /* ]]; then
  # Standalone package (tests): copy the directory itself.
  cp -a "$package_dir/." "$isolated/"
  iso_pkg="$isolated"
else
  # Repository-relative path (CI): copy the repo, excluding heavy dirs.
  tar -cf - --hard-dereference --exclude='.git' --exclude='node_modules' -C "$source_root" . \
    | tar -xf - -C "$isolated"
  # Install dependencies from the lockfile so workspace symlinks point
  # inside the isolated tree.  --frozen-lockfile prevents resolution
  # changes; --ignore-scripts prevents lifecycle hooks from running
  # before the manifest is stamped.
  (cd "$isolated" && bun install --frozen-lockfile --ignore-scripts) >&2
  iso_pkg="$isolated/$package_dir"
fi

# Stamp version and repository.url on the isolated manifest, matching
# the publisher scripts.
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
  # A relative pre-build path is stored in release-version-args.json
  # relative to the repository root.  When RELEASE_SOURCE_ROOT puts the
  # source tree elsewhere (the manual worker path), $root is the workflow
  # checkout and the cwd may be the source tree, so a bare relative path
  # would resolve against the wrong checkout.  Anchor it to $root.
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
