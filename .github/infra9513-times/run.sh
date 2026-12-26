#!/usr/bin/env bash
set -euo pipefail
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")")
out=${1:?usage: run.sh OUTPUT_DIRECTORY}
work=${RUNNER_TEMP:?}/times
mkdir -p "$out" "$work"
(cd "$packet" && sha256sum --check SHA256SUMS)
source=dd03eb4b58507cfd94eab58f1d405667e3ff23b2
git init --quiet "$work/legion"
git -C "$work/legion" fetch --quiet --depth=1 https://github.com/cybermonklabs/legion "$source"
git -C "$work/legion" checkout --quiet "$source"
git -C "$work/legion" apply "$packet/overlay.patch"
export GOTOOLCHAIN=auto
cd "$work/legion/packages/envoy"
go test -c -tags natslive -o "$work/cases.test" ./internal/catchup
cd internal/catchup
lscpu > "$out/lscpu.txt"
grep 'Model name' "$out/lscpu.txt"
one() {
  code=0
  "$1/cases.test" -test.run "^$3\$" -test.v -test.count=1 -test.timeout=54s > "$2/$4-$3.log" 2>&1 || code=$?
  echo "$code" > "$2/$4-$3.exit"
}
export -f one
for round in 1 2 3; do
  xargs -P 12 -I CASE bash -c 'one "$@"' _ "$work" "$out" CASE "$round" < "$packet/cases.txt"
done
grep -hE '^--- (PASS|FAIL|SKIP)' "$out"/*.log | sort
