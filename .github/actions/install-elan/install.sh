#!/usr/bin/env bash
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
    echo "::error::install-elan: .github/ci-tools.yaml holds no elan row for a $machine runner" >&2
    exit 1
    ;;
esac

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-tools.sh
source "$script_dir/../../scripts/ci-tools.sh"
export CI_TOOLS_MANIFEST="$script_dir/../../ci-tools.yaml"
stage=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/elan-init.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
tarball="$stage/$(basename "$(ci_tools_field "$row" primary)")"
ci_tools_fetch "$row" "$tarball"
tar -xzf "$tarball" -C "$stage" elan-init
ELAN_HOME="$elan_home" "$stage/elan-init" -y --no-modify-path --default-toolchain none
"$elan_home/bin/elan" --version
