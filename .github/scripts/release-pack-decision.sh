#!/usr/bin/env bash
# Decides whether a package's packed contents changed since the previous release,
# by comparing the tarball packed at HEAD (after a full release-equivalent build)
# with the tarball published for the previous version.
#
# Usage:
#   release-pack-decision.sh [options] <package-dir> <previous-version> <npm-name>...
#   release-pack-decision.sh --previous-tarball <tarball> [options] <package-dir> <npm-name>...
#
# Options:
#   --previous-tarball <tarball>  Use a local tarball instead of downloading from npm.
#   --pre-build <script>         Run <script> <package-dir> <staging-dir> before packing.
#                                The script may create <staging-dir>/pack-from/ — when it
#                                does, bun pm pack runs there instead of in <package-dir>.
#                                It may also create build artifacts in <package-dir> (e.g.
#                                dist/, legion/) which are removed after packing.
#
# When the previous version is 0.0.0 the package has no prior release and the
# decision is always "changed".
#
# The comparison normalises only the top-level "version" field (stripped from
# every package.json and plugin.json inside each tarball).  All other entries,
# including dist/, links, file modes and dependency metadata, are compared.
#
# Output (one line): changed | unchanged
# Exit: 0 on a decision, 1 on an error that prevented a decision, 2 on bad args.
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
  previous=0.0.1  # placeholder; not used when tarball is given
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

# --- Hash a tarball's content after stripping version-only noise ---
# Strips only the top-level .version key from package.json and plugin.json.
# Includes every entry: dist/, links, file modes and dependency metadata.
hash_tarball() {
  local tgz=$1 extract="$work/extract-$$-$RANDOM"
  rm -rf "$extract"
  mkdir -p "$extract"
  tar -xzf "$tgz" -C "$extract" 2>/dev/null || tar -xf "$tgz" -C "$extract"
  # Strip top-level .version from manifests; leave dependency versions intact.
  while IFS= read -r -d '' manifest; do
    jq 'del(.version)' "$manifest" > "$manifest.tmp" && mv "$manifest.tmp" "$manifest"
  done < <(find "$extract" \( -name package.json -o -name plugin.json \) -print0)
  # Hash content, permissions and symlink targets together.
  (cd "$extract" && \
   find . -type f -print0 | sort -z | xargs -0 sha256sum && \
   find . -type f -print0 | sort -z | xargs -0 stat -c '%a %n' && \
   find . -type l -print0 | sort -z | xargs -0 -I{} sh -c 'printf "%s -> %s\n" "$1" "$(readlink "$1")"' _ {} \
  ) | sha256sum | awk '{print $1}'
}

# --- Pre-build: run the build that the release workflow runs ---
# When --pre-build is given, the script produces build artifacts (dist/, legion/)
# in package_dir or creates a staging/pack-from/ directory for packing.
staging="$work/staging"
mkdir -p "$staging"
pack_dir="$package_dir"  # may be overridden by pre-build

had_dist=$( [ -d "$package_dir/dist" ] && echo true || echo false )
had_legion=$( [ -d "$package_dir/legion" ] && echo true || echo false )
saved_manifest=""

if [ -n "$pre_build_script" ]; then
  manifest="$package_dir/package.json"
  # Save the original manifest before any pre-build modifications.
  if [ -f "$manifest" ]; then
    saved_manifest="$work/package.json.saved"
    cp "$manifest" "$saved_manifest"
  fi
  if ! bash "$pre_build_script" "$package_dir" "$staging"; then
    printf 'release-pack-decision.sh: pre-build script failed\n' >&2
    # Restore manifest on failure.
    if [ -n "$saved_manifest" ]; then
      mv "$saved_manifest" "$manifest"
    fi
    exit 1
  fi
  # If pre-build created a pack-from directory, pack from there.
  if [ -d "$staging/pack-from" ]; then
    pack_dir="$staging/pack-from"
  fi
fi

# --- Pack at HEAD into a private directory ---
# The prepack builds dist/ so the tarball carries the same content as a published
# release.  omp plugins keep omp.extensions pointed at source for dev sessions;
# the release workflow rewrites it to the dist bundle before packing.  This
# script does the same, in place, and restores the original after packing.
head_dest="$work/head"
mkdir -p "$head_dest"
pack_manifest="$pack_dir/package.json"
saved_pack_manifest=""
if [ -f "$pack_manifest" ] && [ "$pack_dir" = "$package_dir" ] && [ -z "$saved_manifest" ]; then
  # Only save if pre-build didn't already save it.
  extensions=$(jq -c '.omp.extensions // empty' "$pack_manifest")
  if [ -n "$extensions" ] && ! jq -e '.omp.extensions | all(startswith("dist/"))' "$pack_manifest" >/dev/null 2>&1; then
    saved_pack_manifest="$work/pack-manifest.saved"
    cp "$pack_manifest" "$saved_pack_manifest"
    jq '.omp.extensions = [.omp.extensions[] | capture("(?<stem>[^/]+)\\.[^.]+$").stem | "dist/\(.).js"]' \
      "$pack_manifest" > "$pack_manifest.tmp" && mv "$pack_manifest.tmp" "$pack_manifest"
  fi
elif [ -f "$pack_manifest" ] && [ "$pack_dir" = "$package_dir" ] && [ -n "$saved_manifest" ]; then
  # Pre-build already saved it; still rewrite extensions if needed.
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

# Restore the original manifest whether or not packing succeeded.
if [ -n "$saved_pack_manifest" ]; then
  mv "$saved_pack_manifest" "$pack_manifest"
elif [ -n "$saved_manifest" ]; then
  mv "$saved_manifest" "$package_dir/package.json"
fi

# Clean up pre-build artifacts in the original package directory: remove only
# directories the pre-build created (they did not exist beforehand).
if ! $had_dist && [ -d "$package_dir/dist" ]; then rm -rf "$package_dir/dist"; fi
if ! $had_legion && [ -d "$package_dir/legion" ]; then rm -rf "$package_dir/legion"; fi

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

# --- Obtain the previous tarball ---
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
