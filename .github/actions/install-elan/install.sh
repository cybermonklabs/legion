#!/usr/bin/env bash
# .github/actions/install-elan/install.sh <elan home>
#
# The one install of elan, the Lean toolchain manager: the action beside it runs it for CI with
# $RUNNER_TEMP/elan, and tests/models/models.py runs it in a pod when `lake` is not on PATH. It
# installs nothing when <elan home>/bin/elan is already there. Otherwise it fetches the `elan` row of
# .github/ci-tools.yaml, or `elan-aarch64` on an arm64 machine, through ci_tools_fetch, and runs
# elan-init with no default toolchain: `lake` installs the toolchain the project's lean-toolchain
# names on its first build.
set -euo pipefail

if [[ $# != 1 || -z $1 ]]; then
  echo 'usage: install.sh <elan home>' >&2
  exit 2
fi
elan_home=$1
if [ -x "$elan_home/bin/elan" ]; then
  exit 0
fi

machine=$(uname -m)
case "$machine" in
  x86_64) row=elan ;;
  aarch64 | arm64) row=elan-aarch64 ;;
  *)
    echo "::error::install-elan: .github/ci-tools.yaml holds no elan row for a $machine runner" >&2
    exit 1
    ;;
esac

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-tools.sh
source "$script_dir/../../scripts/ci-tools.sh"
stage=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/elan-init.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
tarball="$stage/$(basename "$(ci_tools_field "$row" primary)")"
ci_tools_fetch "$row" "$tarball"
tar -xzf "$tarball" -C "$stage" elan-init
ELAN_HOME="$elan_home" "$stage/elan-init" -y --no-modify-path --default-toolchain none
