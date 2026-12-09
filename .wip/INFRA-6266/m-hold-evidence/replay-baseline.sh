#!/usr/bin/env bash
# Evidence only; makes no commit, bookmark, push or network write.
root=${1:?usage: bash replay-baseline.sh WORKSPACE [negative]}
mode=${2:-baseline}
: "${TMPDIR:?set TMPDIR to the issue scratch volume}"
evidence=$(dirname "$(realpath "$0")")
d=$(mktemp -d "$TMPDIR/hold-at-5dd96109.XXXXXX") || exit 1
cd "$root" || exit 1
(set -o pipefail; git archive 5dd96109c02aa298ac93eeeeada36be58cadc953 | tar -x -C "$d") || exit 1
cp -a --parents tools/go.mod tools/go.sum tools/go.work tools/models tests/models packages/envoy/modelreplay .github/ci-tools.yaml packages/daemon/internal/wakepace/holdmodel "$d/" || exit 1
cp "$evidence/capacity_hold_model_replay_test.go" "$d/packages/daemon/internal/wakepace/capacity_hold_model_replay_test.go" || exit 1
cp "$evidence/replay.qnt" "$d/packages/daemon/internal/wakepace/holdmodel/replay.qnt" || exit 1
printf '%s\n' "$d" > "$evidence/$mode-tree.txt"
printf 'baseline tree: %s\n' "$d"
export GOCACHE=/legion/scratch/tmp/m-claim-go-build
export GOMODCACHE=/legion/scratch/tmp/m-claim-go-mod
export MODELS_TOOLS_DIR=/legion/scratch/tmp/legion-models-tools
export QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home
export PATH="$MODELS_TOOLS_DIR/quint-0.35.0:$PATH"
export GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1
export LEGION_TEST_MODEL_TRACE_CACHE="$evidence/trace-cache"
pattern='^TestCapacityHoldModelAgreesWithTheCode$'
if [ "$mode" = negative ]; then
  cd "$d" || exit 1
  git apply "$root/packages/daemon/internal/wakepace/holdmodel/faults/code-strict-priority.patch" || exit 1
  pattern='^TestCapacityHoldModelAgreesWithTheCode$/^share$'
fi
memory=$(cat /sys/fs/cgroup/memory/memory.usage_in_bytes) || exit 1
printf 'cgroup memory before Go replay: %s bytes\n' "$memory"
if [ "$memory" -gt 5368709120 ]; then
  printf 'Go replay deferred: cgroup memory exceeds 5 GiB\n' >&2
  exit 75
fi
cd "$d" || exit 1
printf "go -C packages/daemon test -count=1 -v -run '%s' ./internal/wakepace\n" "$pattern"
go -C packages/daemon test -count=1 -v -run "$pattern" ./internal/wakepace 2>&1 | tee "$evidence/$mode-replay.log"
status=${PIPESTATUS[0]}
printf 'go test exit status: %s\n' "$status" | tee -a "$evidence/$mode-replay.log"
exit "$status"
