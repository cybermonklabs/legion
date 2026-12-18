#!/usr/bin/env bash
# The prepared files of a CI image recipe: the files its apt locks (`<context>/apt/<stem>.<arch>.lock`)
# and its `<context>/sources.lock` name, which its RUNs install and build from with no network.
# bazel/deb/apt_archives.bzl fetches them, one repository for each recipe and architecture,
# @ci_image_inputs_<Dockerfile stem, - as _>_<arch>//:files; every verb reads the rows through
# apt-lock-lib.sh's apt_recipe_downloads, the parser that rule reads them with.
#
#   check <context> <arch> <directory>
#       .github/workflows/ci-image-build.yaml's build job, before the build: <directory> must hold
#       exactly the files the recipe's <arch> locks and sources.lock name, each a regular file at
#       its SHA-256. Then it adds this checkout's apt-install-locked.sh and apt-lock-lib.sh, which
#       the recipe's RUNs run, so the job that pushes trusts no code or bytes another job made.
#   prepare <dockerfile> <arch> <directory>
#       That workflow's inputs job: builds the recipe's filegroup for <arch>, which takes each file
#       from the repository cache or downloads it by its SHA-256, copies the files into
#       <directory>, and checks them as `check` does, adding no script.
#   fill <runner arch> <cache>
#       .github/workflows/ci-caches.yaml's bazel-image-inputs job, for a runner of RUNNER_ARCH X64 or
#       ARM64: builds the filegroup of every recipe .github/scripts/ci_images.py registers
#       preparation sources for, on that architecture, with <cache> as the repository cache, and
#       keeps in it only the content-addressed files those recipes' rows name, each of which it
#       must hold.
#
# BAZEL names the Bazel command (default: bazel). Run from the root of the checkout.
set -euo pipefail
export LC_ALL=C
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/apt-lock-lib.sh
. "$script_dir/apt-lock-lib.sh"
bazel=${BAZEL:-bazel}

# target <dockerfile> <arch>: the recipe's filegroup for that architecture.
target() {
  local stem
  stem=$(basename "$1" .Dockerfile)
  printf '@ci_image_inputs_%s_%s//:files\n' "${stem//-/_}" "$2"
}

# exact <context> <arch> <directory>: refuses a directory that does not hold exactly the recipe's
# files for that architecture, each at its SHA-256.
exact() {
  local context=$1 arch=$2 directory=$3 rows entry
  rows=$(apt_recipe_downloads "$context" "$arch")
  while IFS= read -r entry; do
    if ! awk -v file="$entry" '$1 == file { found = 1 } END { exit !found }' <<<"$rows"; then
      echo "image-inputs: $directory holds $entry, which no lock row of $context names" >&2
      return 1
    fi
  done < <(ls -A "$directory")
  awk '{ print $1, $2 }' <<<"$rows" | apt_check_files "$directory"
}

case "${1:-}" in
  check)
    [ "$#" -eq 4 ] || { echo "usage: image-inputs.sh check <context> <arch> <directory>" >&2; exit 2; }
    exact "$2" "$3" "$4"
    install -m 0644 "$script_dir/apt-install-locked.sh" "$script_dir/apt-lock-lib.sh" "$4/"
    echo "image-inputs: $4 holds the files of $2's $3 locks, each at its SHA-256, and this checkout's installer"
    ;;
  prepare)
    [ "$#" -eq 4 ] || { echo "usage: image-inputs.sh prepare <dockerfile> <arch> <directory>" >&2; exit 2; }
    dockerfile=$2 arch=$3 directory=$4
    group=$(target "$dockerfile" "$arch")
    "$bazel" build "$group"
    execroot=$("$bazel" info execution_root)
    mkdir -p "$directory"
    while IFS= read -r path; do
      cp -L "$execroot/$path" "$directory/"
    done < <("$bazel" cquery --output=files "$group")
    exact "$(dirname "$dockerfile")" "$arch" "$directory"
    echo "image-inputs: $group copied into $directory, each file at its SHA-256"
    ;;
  fill)
    [ "$#" -eq 3 ] || { echo "usage: image-inputs.sh fill <runner arch> <cache>" >&2; exit 2; }
    case $2 in
      X64) arch=amd64 ;;
      ARM64) arch=arm64 ;;
      *) echo "image-inputs: no recipe architecture for runner architecture $2" >&2; exit 1 ;;
    esac
    cache=$3
    dockerfiles=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts ARCH="$arch" python3 -c '
import os

from ci_images import BUILT_IMAGES

platform = "linux/" + os.environ["ARCH"]
for dockerfile, image in BUILT_IMAGES.items():
    if image.preparation and platform in image.platforms:
        print(dockerfile)
')
    [ -n "$dockerfiles" ] || { echo "image-inputs: no recipe of ci_images.py's BUILT_IMAGES takes prepared files on linux/$arch" >&2; exit 1; }
    mkdir -p "$cache"
    keep=""
    while IFS= read -r dockerfile; do
      [ -n "$dockerfile" ] || continue
      "$bazel" build --repository_cache="$cache" "$(target "$dockerfile" "$arch")"
      keep+=$(apt_recipe_downloads "$(dirname "$dockerfile")" "$arch" | awk '{ print $2 }')$'\n'
    done <<<"$dockerfiles"
    entries="$cache/content_addressable/sha256"
    mkdir -p "$entries"
    for entry in "$entries"/*; do
      [ -e "$entry" ] || continue
      grep -qxF -- "$(basename "$entry")" <<<"$keep" || rm -rf -- "$entry"
    done
    while IFS= read -r sha256; do
      [ -n "$sha256" ] || continue
      [ -f "$entries/$sha256/file" ] || { echo "image-inputs: $cache holds no content-addressed file $sha256" >&2; exit 1; }
    done < <(sort -u <<<"$keep")
    line="image-inputs: $(find "$entries" -mindepth 1 -maxdepth 1 | wc -l | tr -d ' ') locked file(s) for $arch, $(du -sh "$cache" | cut -f1) in $cache"
    echo "$line"
    [ -z "${GITHUB_STEP_SUMMARY:-}" ] || echo "$line" >> "$GITHUB_STEP_SUMMARY"
    ;;
  *)
    echo "usage: image-inputs.sh check <context> <arch> <directory> | prepare <dockerfile> <arch> <directory> | fill <runner arch> <cache>" >&2
    exit 2
    ;;
esac
