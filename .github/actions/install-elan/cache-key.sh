#!/usr/bin/env bash
# Print the cache-key suffix for the elan and Lean toolchain pins.
set -euo pipefail

if [[ $# != 2 ]]; then
  echo 'usage: cache-key.sh <ci-tools.yaml> <lean-toolchain>' >&2
  exit 2
fi

case $(uname -m) in
  x86_64) row=elan ;;
  aarch64) row=elan-aarch64 ;;
  *) echo 'cache-key: unsupported runner architecture' >&2; exit 1 ;;
esac

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-tools.sh
source "$script_dir/../../scripts/ci-tools.sh"
export CI_TOOLS_MANIFEST=$1
version=$(ci_tools_field "$row" version)
digest=$(ci_tools_field "$row" digest)
toolchain_hash=$(sha256sum "$2")
printf 'pin=%s-%s-%s\n' "$version" "$digest" "${toolchain_hash%% *}"
