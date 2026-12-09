#!/usr/bin/env bash
# Compile only. The integration owner grants this command a serialized pod slot.
cd /legion/scratch/tmp/infra-6266-mdelivery || exit 2
baseline=/legion/scratch/tmp/mdelivery-at-5dd96109.wEQnPr
evidence=/legion/scratch/tmp/b3-models.dl3Gje/m-delivery-evidence
export GOCACHE=/legion/scratch/tmp/m-claim-go-build
export GOMODCACHE=/legion/scratch/tmp/m-claim-go-mod
export MODELS_TOOLS_DIR=/legion/scratch/tmp/legion-models-tools
export QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home
export GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1
cp "$evidence/role_delivery_model_replay_test.go" "$baseline/packages/daemon/internal/daemon/" || exit
cp "$evidence/replay.qnt" "$baseline/tests/models/role-delivery/replay.qnt" || exit
used=$(cat /sys/fs/cgroup/memory/memory.usage_in_bytes) || exit
printf 'cgroup memory before compile: %s\n' "$used"
if (( used > 5368709120 )); then
  printf 'Compile not started: cgroup memory exceeds 5 GiB.\n' >&2
  exit 125
fi
go -C "$baseline/packages/daemon" test -c -o "$baseline/role-delivery-replay.test" ./internal/daemon
