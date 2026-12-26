#!/usr/bin/env bash
set -euo pipefail
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")")
out=${1:?usage: run.sh OUTPUT_DIRECTORY}
work=${RUNNER_TEMP:?}/collect
mkdir -p "$out" "$work"
(cd "$packet" && sha256sum --check SHA256SUMS)
old=d5e2aad52dc8512a3ed07f41996f1c7ded3a969f
new=dd03eb4b58507cfd94eab58f1d405667e3ff23b2
repo=$work/repo
git init --quiet "$repo"
git -C "$repo" remote add origin https://github.com/cybermonklabs/legion
git -C "$repo" fetch --quiet --depth=1 origin "$old" "$new"
git -C "$repo" worktree add --quiet --detach "$work/old" "$old"
git -C "$repo" worktree add --quiet --detach "$work/new" "$new"
git -C "$work/new" apply "$packet/overlay.patch"
case=TestCollectionReclaimsAThousandFollowCyclesAndStagedRegistrations
export GOTOOLCHAIN=auto
for arm in old new; do
  cp "$packet/collect_live_test.$arm.go.txt" "$work/$arm/packages/envoy/internal/catchup/collect_live_test.go"
  (cd "$work/$arm/packages/envoy" && go version && go test -c -tags natslive -o "$work/$arm.test" ./internal/catchup) > "$out/build-$arm.log" 2>&1
done
lscpu > "$out/lscpu.txt"
openssl speed -seconds 3 sha256 > "$out/speed-single.txt" 2>&1
openssl speed -seconds 3 -multi 4 sha256 > "$out/speed-multi.txt" 2>&1
status=0
run() {
  local arm=$1 round=$2
  shift 2
  (cd "$work/$arm/packages/envoy/internal/catchup" && "$work/$arm.test" -test.run "^$case\$" -test.v -test.count=1 -test.timeout=180s "$@") > "$out/$round-$arm.log" 2>&1 || status=1
  grep -hE 'COLLECT_COST|^--- |^panic' "$out/$round-$arm.log" || true
}
run old 1
run new 2
run old 3
run new 4
run new 5-profile "-test.cpuprofile=$out/new.cpu.pprof"
go tool pprof -top -cum -nodecount=80 "$work/new.test" "$out/new.cpu.pprof" > "$out/new.cpu.top.txt" 2>&1 || true
exit "$status"
