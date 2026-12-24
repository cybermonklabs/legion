#!/usr/bin/env bash
set -euo pipefail

bun=$(readlink -f "$1")
node=$(readlink -f "$2")
publisher=$3
install=$4
directory=$5
files=$6
overlay=$7
stamp=$8

work=$(mktemp -d "$PWD/bun-typecheck.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -
if [[ -n "$overlay" ]]; then
  cp -RLf --no-preserve=mode "$overlay/." "$ws/"
fi

bash "$publisher" publish "$install" "$ws"

ln -s "$bun" "$work/bin/bun"
ln -s "$bun" "$work/bin/bunx"
ln -s "$node" "$work/bin/node"
export PATH="$work/bin:$PATH"
export HOME=$work/home
export TMPDIR=$work/tmp
export BUN_INSTALL_CACHE_DIR=$work/bun-cache
export DO_NOT_TRACK=1
export NO_COLOR=1

(cd "$ws/$directory" && "$bun" x tsc --noEmit)
: > "$stamp"
