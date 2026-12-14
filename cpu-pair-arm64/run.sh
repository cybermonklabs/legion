#!/usr/bin/env bash
set -euo pipefail
if (($# != 0)); then
  printf 'usage: run.sh (inside the prepared native ARM64 remote Job)\n' >&2
  exit 64
fi
: "${RT_ROOT:?the existing runner must supply RT_ROOT}"
: "${RT_SECOND_ROOT:?the existing runner must supply --second-ref}"
case "$(uname -m)" in
  aarch64 | arm64) ;;
  *) printf 'cpu-pair-arm64: native ARM64 is required\n' >&2; exit 64 ;;
esac
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
export TMPDIR=/work/tmp
scratch=$(mktemp -d "$TMPDIR/cpu-pair-arm64.XXXXXX")
export HOME="$scratch/home" XDG_CONFIG_HOME="$scratch/config" XDG_CACHE_HOME="$scratch/cache"
export GOCACHE="$scratch/go-cache" GOMODCACHE="$scratch/go-mod" GOPATH="$scratch/go-path"
export BUN_INSTALL_CACHE_DIR="$scratch/bun-cache" BUN_RUNTIME_TRANSPILER_CACHE_PATH=0
export GOTOOLCHAIN=local
mkdir -p "$HOME" "$XDG_CONFIG_HOME" "$XDG_CACHE_HOME" "$GOCACHE" "$GOMODCACHE" "$GOPATH" "$BUN_INSTALL_CACHE_DIR"
exec python3 "$here/pair.py" "$RT_ROOT" "$RT_SECOND_ROOT" /work/tmp/cpu-pair-arm64-out "$scratch"
