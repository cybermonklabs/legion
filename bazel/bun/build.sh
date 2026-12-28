#!/usr/bin/env bash
set -euo pipefail

bun=$(readlink -f "$1")
publisher=$2
install=$3
directory=$4
script=$5
out_dir=$6
output=$PWD/$7
files=$8
overlay=$9
names=${10}
shift 10

work=$(mktemp -d "$PWD/bun-build.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -
if [[ -n "$overlay" ]]; then
  cp -RLf --no-preserve=mode "$overlay/." "$ws/"
fi

if [[ -n "$names" ]]; then
  tr : '\n' <<< "$names" | xargs -d '\n' sort -u > "$work/names"
  LC_ALL=C TAR_OPTIONS= tar -xpf "$install" -C "$ws" -T "$work/names"
else
  bash "$publisher" publish "$install" "$ws"
fi

for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
export PATH="$work/bin:$PATH"
export HOME=$work/home
export TMPDIR=$work/tmp
export BUN_INSTALL_CACHE_DIR=$work/bun-cache
export DO_NOT_TRACK=1
export NO_COLOR=1

if [[ -n "$script" ]]; then
  (cd "$ws/$directory" && "$bun" --bun run "$script")
else
  (($# > 0)) || {
    echo "build.sh: no script and no command to run" >&2
    exit 2
  }
  (cd "$ws/$directory" && "$@")
fi
[ -d "$ws/$directory/$out_dir" ] || {
  echo "build.sh: ${script:+bun run $script}${script:-$*} wrote no $directory/$out_dir" >&2
  exit 1
}
mkdir -p "$output"
cp -R "$ws/$directory/$out_dir/." "$output/"
