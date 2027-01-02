#!/usr/bin/env bash
set -euo pipefail

bun=$(readlink -f "$1")
publisher=$2
install=$3
files=$4
output=$PWD/$5
shift 5

work=$(mktemp -d "$PWD/bun-output.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin" "$output"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -

publish=(bash "$publisher" publish "$install" "$ws")
if [ "${BUN_OUTPUT_INSTALL_TIMEOUT:-0}" -ne 0 ]; then
  timeout --verbose --signal=KILL "$BUN_OUTPUT_INSTALL_TIMEOUT" "${publish[@]}"
else
  "${publish[@]}"
fi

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
