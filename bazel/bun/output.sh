#!/usr/bin/env bash
set -euo pipefail

output_phase() {
  local utc uptime=unavailable
  utc=$(date -u '+%Y-%m-%dT%H:%M:%S.%NZ' 2>/dev/null) || utc=unavailable
  read -r uptime _ 2>/dev/null < /proc/uptime || uptime=unavailable
  printf 'BUN_PHASE utc=%s clock=linux_proc_uptime monotonic_s=%s pid=%s phase=output:%s edge=%s\n' \
    "$utc" "$uptime" "$BASHPID" "$1" "$2" >&2 || :
  return 0
}

output_phase runner begin

bun=$(readlink -f "$1")
publisher=$2
install=$3
files=$4
output=$PWD/$5
shift 5

work=$(mktemp -d "$PWD/bun-output.XXXXXX")
trap 'output_phase cleanup begin; chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"; output_phase cleanup end' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin" "$output"
output_phase workspace_copy begin
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -
output_phase workspace_copy end

output_phase install begin
bash "$publisher" publish "$install" "$ws"
output_phase install end

for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
for tool in ${BUN_OUTPUT_TOOLS:-}; do ln -s "$(readlink -f "$tool")" "$work/bin/${tool##*/}"; done
export PATH="$work/bin:$PATH"
export HOME=$work/home
export TMPDIR=$work/tmp
export BUN_INSTALL_CACHE_DIR=$work/bun-cache
export DO_NOT_TRACK=1
export NO_COLOR=1

output_phase command begin
(cd "$ws" && "$@" "$output")
output_phase command end
output_phase publication begin
if [ -z "$(ls -A "$output")" ]; then
  echo "output.sh: $* wrote nothing into $output" >&2
  exit 1
fi
output_phase publication end
output_phase runner end
