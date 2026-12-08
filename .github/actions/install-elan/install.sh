#!/usr/bin/env bash
# .github/actions/install-elan/install.sh <elan home>
# .github/actions/install-elan/install.sh --row-digest
#
# The action beside this script runs it in CI with $RUNNER_TEMP/elan.
# To install elan yourself, pass a directory of your choice: a new one, or an elan home you have.
# Use Linux (x86_64 or aarch64) with GNU coreutils, bash 4.2 or later, curl, tar, and Python 3
# with PyYAML.
#
# The row is the elan row of .github/ci-tools.yaml, or its elan-aarch64 row on aarch64, read
# through ci_tools_field.
# --row-digest prints that row's digest alone and installs nothing. Each job that restores the
# elan home from the Actions cache puts this digest in the key, so a new row makes a new key.
#
# The marker <elan home>/install-elan-row names the row the home holds, in one line:
#   <row name> <version> <digest>
# This script writes it after each install that succeeded, and prints the row.
# Where <elan home>/bin/elan is executable, the marker is the line of this runner's row and the
# second word of `elan --version` is the row's version, the script prints that row and fetches
# and installs nothing.
# Otherwise it says why: the home holds no elan, it holds an elan and no marker (an elan home
# a person made has none), its marker names another row, the same version with another digest
# included, or its elan answers another version or none (after `elan self update`, for one).
# Then it fetches the row's tarball through ci_tools_fetch and runs the row's elan-init
# over that home. elan-init installs over an elan home and keeps the toolchains in it, so the
# script deletes no file of the home but its own marker. It removes the marker just before
# elan-init runs, and writes it only once elan-init and `elan --version` have succeeded, so an
# install that fails writes no marker, and one whose elan-init fails leaves none.
# It runs elan-init without a default toolchain, so lake installs the project's toolchain on its
# first build.
set -euo pipefail

if [[ $# != 1 || -z $1 ]]; then
  echo 'usage: install.sh <elan home> | install.sh --row-digest' >&2
  exit 2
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
# Read the row in this shell so the command substitutions below inherit the cache.
ci_tools_field "$row" version >/dev/null
version=$(ci_tools_field "$row" version)
digest=$(ci_tools_field "$row" digest)
if [[ $1 == --row-digest ]]; then
  printf '%s\n' "$digest"
  exit 0
fi

elan_home=$1
marker="$elan_home/install-elan-row"
wanted="$row $version $digest"
print_row() {
  printf 'install-elan: %s holds the %s row: elan %s, sha256 %s\n' "$elan_home" "$row" "$version" "$digest"
}

held=''
if [[ -f $marker ]]; then
  held=$(<"$marker")
fi
if [[ ! -x $elan_home/bin/elan ]]; then
  printf 'install-elan: %s holds no elan, so this installs the %s row\n' "$elan_home" "$row"
elif [[ ! -f $marker ]]; then
  printf 'install-elan: %s holds an elan and no marker of the row it came from, so this installs the %s row over it and keeps its toolchains\n' \
    "$elan_home" "$row"
elif [[ $held != "$wanted" ]]; then
  printf "install-elan: the marker of %s names '%s' and this runner's row is '%s', so this installs the %s row over it and keeps its toolchains\n" \
    "$elan_home" "$held" "$wanted" "$row"
else
  # The marker names the row elan-init installed; elan's own answer says the binary is still it.
  found_version=''
  if found=$("$elan_home/bin/elan" --version); then
    read -r _ found_version _ <<<"$found"
  fi
  if [[ $found_version == "$version" ]]; then
    print_row
    exit 0
  fi
  if [[ -n $found_version ]]; then
    printf "install-elan: the marker of %s names this runner's row, but its elan answers version %s and the row's is %s, so this installs the %s row over it and keeps its toolchains\n" \
      "$elan_home" "$found_version" "$version" "$row"
  else
    printf "install-elan: the marker of %s names this runner's row, but its elan answers no version this run can read and the row's is %s, so this installs the %s row over it and keeps its toolchains\n" \
      "$elan_home" "$version" "$row"
  fi
fi

primary=$(ci_tools_field "$row" primary)
stage=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/elan-init.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
tarball="$stage/${primary##*/}"
ci_tools_fetch "$row" "$tarball"
tar -xzf "$tarball" -C "$stage" elan-init
rm -f -- "$marker"
ELAN_HOME="$elan_home" "$stage/elan-init" -y --no-modify-path --default-toolchain none
"$elan_home/bin/elan" --version
printf '%s\n' "$wanted" > "$marker"
print_row
