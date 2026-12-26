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

printf 'bun-output phase=install-publication-begin elapsed_s=%s\n' "$SECONDS" >&2 || :
bash "$publisher" publish "$install" "$ws"
printf 'bun-output phase=install-publication-end elapsed_s=%s\n' "$SECONDS" >&2 || :

for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
for tool in ${BUN_OUTPUT_TOOLS:-}; do ln -s "$(readlink -f "$tool")" "$work/bin/${tool##*/}"; done
export PATH="$work/bin:$PATH"
export HOME=$work/home
export TMPDIR=$work/tmp
export BUN_INSTALL_CACHE_DIR=$work/bun-cache
export DO_NOT_TRACK=1
export NO_COLOR=1

printf 'bun-output phase=payload-begin elapsed_s=%s\n' "$SECONDS" >&2 || :
(cd "$ws" && "$@" "$output")
printf 'bun-output phase=payload-end elapsed_s=%s\n' "$SECONDS" >&2 || :
if [ -z "$(ls -A "$output")" ]; then
  echo "output.sh: $* wrote nothing into $output" >&2
  exit 1
fi
