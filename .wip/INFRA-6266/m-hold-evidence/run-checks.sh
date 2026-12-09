#!/usr/bin/env bash
root=${1:?usage: bash run-checks.sh WORKSPACE}
evidence=$(dirname "$(realpath "$0")")
cd "$root" || exit 1
export GOCACHE=/legion/scratch/tmp/m-claim-go-build
export GOMODCACHE=/legion/scratch/tmp/m-claim-go-mod
export MODELS_TOOLS_DIR=/legion/scratch/tmp/legion-models-tools
export QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home
export PATH="$MODELS_TOOLS_DIR/quint-0.35.0:$PATH"
export GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1
printf 'GOCACHE=%s\nGOMODCACHE=%s\nMODELS_TOOLS_DIR=%s\nQUINT_HOME=%s\nGOMEMLIMIT=%s\nGOGC=%s\nGOMAXPROCS=%s\nGOFLAGS=%s\n' "$GOCACHE" "$GOMODCACHE" "$MODELS_TOOLS_DIR" "$QUINT_HOME" "$GOMEMLIMIT" "$GOGC" "$GOMAXPROCS" "$GOFLAGS" | tee "$evidence/environment.log"
check() {
  local label=$1 memory status
  shift
  memory=$(cat /sys/fs/cgroup/memory/memory.usage_in_bytes) || return 1
  printf 'cgroup memory before %s: %s bytes\n' "$label" "$memory"
  if [ "$memory" -gt 5368709120 ]; then printf 'Deferred at memory guard\n' >&2; return 75; fi
  printf '%q ' "$@"; printf '\n'
  "$@" 2>&1 | tee "$evidence/$label.log"
  status=${PIPESTATUS[0]}
  printf '%s exit status: %s\n' "$label" "$status" | tee -a "$evidence/statuses.log"
  return "$status"
}
check spec-check-tree go -C packages/envoy run ./cmd/spec-check tree --dir ../../.dispatch/spec --allow-empty || exit $?
check spec-check-checks go -C packages/envoy run ./cmd/spec-check checks --dir ../../.dispatch/spec --job formal-models || exit $?
check selectors node "$evidence/check-selectors.mjs" "$root" || exit $?
check validate go -C tools run ./models/cmd/models validate || exit $?
check ci go -C tools run ./models/cmd/models run m-hold --depth ci --property aThirdReportFromASecondClaimTrips --stage typecheck --stage test --jobs 1 --report "$evidence/ci.jsonl" --summary "$evidence/ci-summary.md" || exit $?
check sim go -C tools run ./models/cmd/models run m-hold --depth sim --seed 0x626605 --samples 1000 --steps 9 --jobs 1 --report "$evidence/sim.jsonl" --summary "$evidence/sim-summary.md" || exit $?
check biome /legion/scratch/tmp/m-claim-biome-2.5.15/node_modules/.bin/biome check tests/models/manifest.json --colors=off --max-diagnostics=none || exit $?
memory=$(cat /sys/fs/cgroup/memory/memory.usage_in_bytes) || exit 1
printf 'cgroup memory before reads: %s bytes\n' "$memory"
if [ "$memory" -gt 5368709120 ]; then exit 75; fi
printf 'go -C tools run ./models/cmd/models reads | diff - tests/models/reads.txt\n'
(set -o pipefail; go -C tools run ./models/cmd/models reads | diff - tests/models/reads.txt) 2>&1 | tee "$evidence/reads.log"
status=${PIPESTATUS[0]}
printf 'reads exit status: %s\n' "$status" | tee -a "$evidence/statuses.log"
if [ "$status" -ne 0 ]; then exit "$status"; fi
bash "$evidence/replay-baseline.sh" "$root"
status=$?
printf 'baseline replay exit status: %s\n' "$status" | tee -a "$evidence/statuses.log"
if [ "$status" -ne 0 ]; then exit "$status"; fi
bash "$evidence/replay-baseline.sh" "$root" negative
status=$?
printf 'negative replay exit status (expected 1): %s\n' "$status" | tee -a "$evidence/statuses.log"
if [ "$status" -ne 1 ]; then exit 1; fi
