#!/usr/bin/env bash
# .github/actions/install-elan/install.sh <elan home>
#
# The action beside this script runs it in CI with $RUNNER_TEMP/elan.
# To install elan yourself, pass a directory of your choice.
# To fetch and install, use Linux (x86_64 or aarch64) with GNU coreutils, bash 4.2 or later,
# curl, tar, and Python 3 with PyYAML.
# This script installs nothing if <elan home>/bin/elan already exists.
# Otherwise it fetches the elan row of .github/ci-tools.yaml (elan-aarch64 on aarch64) through ci_tools_fetch.
# It runs elan-init without a default toolchain, so lake installs the project's toolchain on its first build.
. "$(dirname "${BASH_SOURCE[0]}")/../../scripts/ci-log-command.sh" || exit "$?"
set -euo pipefail

if [[ $# != 1 || -z $1 ]]; then
  echo 'usage: install.sh <elan home>' >&2
  exit 2
fi
elan_home=$1
if [ -x "$elan_home/bin/elan" ]; then
  exit 0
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
    { printf '%s' "install-elan: .github/ci-tools.yaml holds no elan row for a $machine runner" | ci_log_command error || exit "$?"; }
    exit 1
    ;;
esac

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-tools.sh
source "$script_dir/../../scripts/ci-tools.sh"
# Only the checkout's manifest pins this install. The helper's override is for tests.
export CI_TOOLS_MANIFEST="$script_dir/../../ci-tools.yaml"
stage=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/elan-init.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
tarball="$stage/$(basename "$(ci_tools_field "$row" primary)")"
ci_tools_fetch "$row" "$tarball"
tar -xzf "$tarball" -C "$stage" elan-init
ELAN_HOME="$elan_home" "$stage/elan-init" -y --no-modify-path --default-toolchain none
"$elan_home/bin/elan" --version
