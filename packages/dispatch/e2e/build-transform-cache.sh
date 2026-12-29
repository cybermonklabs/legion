#!/usr/bin/env bash
set -euo pipefail

[[ $# -ge 9 && $9 =~ ^[0-9]+$ && $# -ge $((9 + $9)) ]] || {
  printf 'Usage: %s NODE PUBLISHER INSTALL SOURCES GENERATED BIN OUTPUT DIRECTORY N OVERLAY... PLAYWRIGHT_ARG...\n' "$0" >&2
  exit 2
}
node=$PWD/$1
publisher=$2
install=$3
sources=$4
generated=$5
bin=$6
output=$PWD/$7
directory=$8
overlays=("${@:10:$9}")
shift "$((9 + $9))"

work=$(mktemp -d "$PWD/transform-cache.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$output"
tar -c -h -T "$sources" -f - | tar -x -C "$ws" -f -
tar -c -h -C "$bin" -T "$generated" -f - | tar -x -C "$ws" -f -
for overlay in "${overlays[@]}"; do
  cp -RLf --no-preserve=mode "$overlay/." "$ws/"
done
bash "$publisher" publish "$install" "$ws"

cd "$ws/$directory"
if ! HOME=$work/home TMPDIR=$work/tmp PWTEST_CACHE_DIR=$output PWTEST_CACHE_ROOT=$(cd "$ws" && pwd -P) \
  "$node" node_modules/@playwright/test/cli.js test --list "$@" > "$work/list.txt" 2>&1; then
  cat -- "$work/list.txt" >&2
  echo "build-transform-cache.sh: playwright test --list $* failed in $PWD" >&2
  exit 1
fi
if [ -z "$(ls -A "$output")" ]; then
  echo "build-transform-cache.sh: playwright test --list $* compiled nothing into $output" >&2
  exit 1
fi
