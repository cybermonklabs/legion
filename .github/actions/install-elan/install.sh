#!/usr/bin/env bash
# .github/actions/install-elan/install.sh <elan home>
# .github/actions/install-elan/install.sh --digest
#
# The action beside this script runs it in CI with $RUNNER_TEMP/elan.
# To install elan yourself, pass a directory of your choice.
# To fetch and install, use Linux (x86_64 or aarch64) with GNU coreutils, bash 4.2 or later,
# curl, tar, and Python 3 with PyYAML.
# This script installs nothing if <elan home>/bin/elan already exists.
# Otherwise it fetches the elan row of .github/ci-tools.yaml (elan-aarch64 on aarch64) through ci_tools_fetch.
# It runs elan-init without a default toolchain, so lake installs the project's toolchain on its first build.
# --digest prints `digest=<the sha256 of that row>` and installs nothing: the elan home's cache key
# carries it (ci.yaml's and ci-caches.yaml's step "Read the elan row's digest"), so a restored home
# holds the elan an install from the row would put on PATH.
set -euo pipefail

if [[ $# != 1 || -z $1 ]]; then
  echo 'usage: install.sh <elan home> | install.sh --digest' >&2
  exit 2
fi
digest_only=false
if [ "$1" = --digest ]; then
  digest_only=true
else
  elan_home=$1
  if [ -x "$elan_home/bin/elan" ]; then
    exit 0
  fi
fi

if [[ $(uname -s) != Linux ]]; then
  printf 'install-elan: Linux is required\n' >&2
  exit 1
fi

if (( BASH_VERSINFO[0] < 4 || (BASH_VERSINFO[0] == 4 && BASH_VERSINFO[1] < 2) )); then
  printf 'install-elan: bash 4.2 or later is required\n' >&2
  exit 1
fi
missing=()
for command_name in curl sha256sum tar python3; do
  if ! command -v "$command_name" >/dev/null 2>&1; then
    missing+=("$command_name")
  fi
done
if command -v python3 >/dev/null 2>&1 && ! python3 -B -c 'import yaml' >/dev/null 2>&1; then
  missing+=('PyYAML (python3 import yaml)')
fi
if [[ -n ${missing[0]-} ]]; then
  printf 'install-elan: missing prerequisites: %s\n' "${missing[*]}" >&2
  exit 1
fi

machine=$(uname -m)
case "$machine" in
  x86_64) row=elan ;;
  aarch64) row=elan-aarch64 ;;
  *)
    echo "::error::install-elan: .github/ci-tools.yaml holds no elan row for a $machine runner" >&2
    exit 1
    ;;
esac

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-tools.sh
source "$script_dir/../../scripts/ci-tools.sh"
# Only the checkout's manifest pins this install. The helper's override is for tests.
export CI_TOOLS_MANIFEST="$script_dir/../../ci-tools.yaml"
if [ "$digest_only" = true ]; then
  digest=$(ci_tools_digest "$row")
  [[ $digest =~ ^[0-9a-f]{64}$ ]] || {
    echo "::error::install-elan: the $row row of .github/ci-tools.yaml gives the digest '$digest', not 64 hex digits" >&2
    exit 1
  }
  echo "digest=$digest"
  exit 0
fi
stage=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/elan-init.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
tarball="$stage/$(basename "$(ci_tools_field "$row" primary)")"
ci_tools_fetch "$row" "$tarball"
tar -xzf "$tarball" -C "$stage" elan-init
ELAN_HOME="$elan_home" "$stage/elan-init" -y --no-modify-path --default-toolchain none
"$elan_home/bin/elan" --version
