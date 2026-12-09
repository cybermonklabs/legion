#!/usr/bin/env bash
# The evidence checkout never merges. Preparation changes only the mktemp directory it prints.
set -o pipefail
workspace=/legion/scratch/tmp/infra-6266-mdelivery
evidence=/legion/scratch/tmp/b3-models.dl3Gje/m-delivery-evidence
export GOCACHE=/legion/scratch/tmp/m-claim-go-build
export GOMODCACHE=/legion/scratch/tmp/m-claim-go-mod
export MODELS_TOOLS_DIR=/legion/scratch/tmp/legion-models-tools
export QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home
export GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1
export QUINT=/legion/scratch/tmp/legion-models-tools/quint-0.35.0/quint
export PATH="${QUINT%/*}:$PATH"
if [[ ${1:-} == --prepare ]]; then
  d=$(mktemp -d "${TMPDIR:?}/mdelivery-at-5dd96109.XXXXXX") || exit
  git -C "$workspace" archive 5dd96109c02aa298ac93eeeeada36be58cadc953 | tar -x -C "$d" || exit
  for path in tools/go.mod tools/go.sum tools/go.work .github/ci-tools.yaml; do
    mkdir -p "$d/$(dirname "$path")" || exit
    cp "$workspace/$path" "$d/$path" || exit
  done
  for path in tools/models tests/models packages/envoy/modelreplay; do
    mkdir -p "$d/$path" || exit
    cp -a "$workspace/$path/." "$d/$path/" || exit
  done
  printf '%s\n' "$d"
  exit
fi
if [[ $# != 1 || ! -d $1/packages/daemon/internal/daemon ]]; then
  printf 'usage: %s --prepare | <printed-checkout>\n' "$0" >&2
  exit 2
fi
d=$1
cp "$evidence/role_delivery_model_replay_test.go" "$evidence/role_delivery_model_paths_test.go" "$d/packages/daemon/internal/daemon/" || exit
cp "$evidence/replay.qnt" "$d/tests/models/role-delivery/replay.qnt" || exit
usage=$(cat /sys/fs/cgroup/memory/memory.usage_in_bytes) || exit
printf 'cgroup memory before replay: %s\n' "$usage"
if (( usage > 5368709120 )); then
  printf 'Replay not started: cgroup memory exceeds 5 GiB.\n' >&2
  exit 2
fi
: "${LEGION_TEST_PG_DSN:?Use only the pod test server}"
export LEGION_DELIVERY_MODEL_ROOT="$d/tests/models/role-delivery"
export GOWORK="$d/go.work"
go -C "$d/packages/daemon" test -trimpath -count=1 -v -timeout 8m -run '^TestRoleDeliveryModelAgreesWithTheCode$' ./internal/daemon
