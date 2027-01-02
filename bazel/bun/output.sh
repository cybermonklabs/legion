#!/usr/bin/env bash
set -euo pipefail

bun=$(readlink -f "$1")
publisher=$2
install=$3
files=$4
output=$PWD/$5
generated=$6
shift 6

work=$(mktemp -d "$PWD/bun-output.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin" "$output"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -
if [[ -n "$generated" ]]; then
  while IFS=$'\t' read -r input relative; do
    mkdir -p -- "$(dirname -- "$ws/$relative")"
    cp -L -- "$input" "$ws/$relative"
  done < "$generated"
fi

bash "$publisher" publish "$install" "$ws"

for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
for tool in ${BUN_OUTPUT_TOOLS:-}; do ln -s "$(readlink -f "$tool")" "$work/bin/${tool##*/}"; done
export PATH="$work/bin:$PATH"
export HOME=$work/home
export TMPDIR=$work/tmp
export BUN_INSTALL_CACHE_DIR=$work/bun-cache
export DO_NOT_TRACK=1
export NO_COLOR=1

(cd "$ws" && "$@" "$output")
if [ -z "$(ls -A "$output")" ]; then
  echo "output.sh: $* wrote nothing into $output" >&2
  exit 1
fi
