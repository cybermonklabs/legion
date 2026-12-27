#!/usr/bin/env bash
set -euo pipefail
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")")
out=${1:?usage: run.sh OUTPUT_DIRECTORY ARM}
arm=${2:?usage: run.sh OUTPUT_DIRECTORY ARM}
work=${RUNNER_TEMP:?}/flight
mkdir -p "$out" "$work"
(cd "$packet" && sha256sum --check SHA256SUMS)
lscpu > "$out/lscpu.txt"
export GOTOOLCHAIN=auto GOWORK=off TESTCONTAINERS_RYUK_DISABLED=true
commit=$(cat "$packet/$arm.commit")
git init --quiet "$work/legion"
git -C "$work/legion" fetch --quiet --depth=1 https://github.com/cybermonklabs/legion "$commit"
git -C "$work/legion" checkout --quiet "$commit"
cd "$work/legion/packages/envoy"
go test -c -tags natslive -o "$work/catchup.test" ./internal/catchup
printf '%s %s\n' "$arm" "$commit" > "$out/identity.txt"
cd internal/catchup
one() {
  local code=0
  "$work/catchup.test" -test.run "^$1\$" -test.v -test.count=1 -test.timeout=54s > "$out/$1.log" 2>&1 || code=$?
  printf '%s %s\n' "$1" "$code" >> "$out/results.txt"
}
export -f one
export work out
xargs -P 6 -I{} bash -c 'one {}' < "$packet/cases.txt"
printf 'FLIGHT arm=%s cases=%s failed=%s\n' "$arm" "$(wc -l < "$out/results.txt")" "$(awk '$2 != 0' "$out/results.txt" | wc -l)" | tee "$out/summary.txt"
awk '$2 != 0 {print $1}' "$out/results.txt" | sort
