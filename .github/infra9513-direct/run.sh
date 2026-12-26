#!/usr/bin/env bash
set -euo pipefail
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")")
out=${1:?usage: run.sh OUTPUT_DIRECTORY}
work=${RUNNER_TEMP:?}/collect
mkdir -p "$out" "$work"
(cd "$packet" && sha256sum --check SHA256SUMS)
new=dd03eb4b58507cfd94eab58f1d405667e3ff23b2
repo=$work/repo
git init --quiet "$repo"
git -C "$repo" remote add origin https://github.com/cybermonklabs/legion
git -C "$repo" fetch --quiet --depth=1 origin "$new"
git -C "$repo" worktree add --quiet --detach "$work/new" "$new"
git -C "$work/new" apply "$packet/overlay.patch"
case=TestCollectionReclaimsAThousandFollowCyclesAndStagedRegistrations
export GOTOOLCHAIN=auto
cp "$packet/collect_live_test.go.txt" "$work/new/packages/envoy/internal/catchup/collect_live_test.go"
cp "$packet/rig_live_test.go.txt" "$work/new/packages/envoy/internal/catchup/rig_live_test.go"
(cd "$work/new/packages/envoy" && go version && go test -c -tags natslive -o "$work/new.test" ./internal/catchup) > "$out/build.log" 2>&1
lscpu > "$out/lscpu.txt"
openssl speed -seconds 3 sha256 > "$out/speed-single.txt" 2>&1
openssl speed -seconds 3 -multi 4 sha256 > "$out/speed-multi.txt" 2>&1
status=0
run() {
  local direct=$1 log=$out/$2.log
  (cd "$work/new/packages/envoy/internal/catchup" && PROBE_DIRECT=$direct "$work/new.test" -test.run "^$case\$" -test.v -test.count=1 -test.timeout=180s) > "$log" 2>&1 || status=1
  grep -hE 'COLLECT_COST|^--- |^panic' "$log" || true
}
run 0 1-proxied
run 1 2-direct
run 1 3-direct
run 0 4-proxied
run 0 5-proxied
run 1 6-direct
exit "$status"
