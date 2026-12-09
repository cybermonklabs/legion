#!/usr/bin/env bash
# Run by the integration owner when this batch has the pod's check slot. Do not run beside another batch.
workspace=/legion/scratch/tmp/infra-6266-mdelivery
evidence=/legion/scratch/tmp/b3-models.dl3Gje/m-delivery-evidence
export GOCACHE=/legion/scratch/tmp/m-claim-go-build
export GOMODCACHE=/legion/scratch/tmp/m-claim-go-mod
export MODELS_TOOLS_DIR=/legion/scratch/tmp/legion-models-tools
export QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home
export GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1
export QUINT=/legion/scratch/tmp/legion-models-tools/quint-0.35.0/quint
export PATH="${QUINT%/*}:$PATH"
biome=/legion/scratch/tmp/m-claim-biome-2.5.15/node_modules/.bin/biome
cd "$workspace" || exit 2
mkdir -p "$evidence/logs" || exit 2
status=0
: > "$evidence/logs/status.tsv"

memory_gate() {
  local used
  used=$(cat /sys/fs/cgroup/memory/memory.usage_in_bytes) || return
  printf 'cgroup memory: %s bytes\n' "$used"
  if (( used > 5368709120 )); then
    printf 'NOT STARTED: memory exceeds the common brief 5 GiB threshold.\n' >&2
    return 125
  fi
}
run() {
  local label=$1 code
  shift
  printf '%q ' "$@" > "$evidence/logs/$label.command"
  printf '\n' >> "$evidence/logs/$label.command"
  "$@" > "$evidence/logs/$label.log" 2>&1
  code=$?
  printf '%s\t%s\n' "$label" "$code" >> "$evidence/logs/status.tsv"
  printf '%s: exit %s; %s\n' "$label" "$code" "$evidence/logs/$label.log"
  if (( code != 0 )); then status=1; fi
  return 0
}
go_step() { memory_gate && "$@"; }

# Metadata preparation comes before the final checks. No source/model edit follows these steps.
run format-manifest "$biome" check --write tests/models/manifest.json --colors=off --max-diagnostics=none
run format-replay gofmt -w "$evidence/role_delivery_model_replay_test.go" "$evidence/role_delivery_model_paths_test.go"
run regenerate-reads bash -c '
  used=$(cat /sys/fs/cgroup/memory/memory.usage_in_bytes) || exit
  printf "cgroup memory: %s bytes\n" "$used"
  (( used <= 5368709120 )) || exit 125
  go -C tools run ./models/cmd/models reads > /legion/scratch/tmp/b3-models.dl3Gje/m-delivery-evidence/generated-reads.txt || exit
  cp /legion/scratch/tmp/b3-models.dl3Gje/m-delivery-evidence/generated-reads.txt tests/models/reads.txt
'

run validate go_step go -C tools run ./models/cmd/models validate
run ci-types-tests go_step go -C tools run ./models/cmd/models run m-delivery --depth ci --property aRoleMessageWaits --stage typecheck --stage test --jobs 1
run simulation go_step go -C tools run ./models/cmd/models run m-delivery --depth sim --seed 0x626602 --samples 1000 --steps 16 --jobs 1 --report "$evidence/sim.jsonl" --summary "$evidence/sim-summary.md"

spec_tree() {
  memory_gate || return
  (cd "$workspace/packages/envoy" && go run ./cmd/spec-check tree --dir ../../.dispatch/spec --allow-empty)
}
spec_checks() {
  memory_gate || return
  (cd "$workspace/packages/envoy" && go run ./cmd/spec-check checks --dir ../../.dispatch/spec --job formal-models) > "$evidence/spec-checks.json"
  local code=$?
  cat "$evidence/spec-checks.json"
  return "$code"
}
run spec-tree spec_tree
run spec-checks spec_checks
run selectors-equal bash -c '
  (set -o pipefail; jq -r '\''.models[] | select(.id == "m-delivery") | .properties[] | "m-delivery " + .name'\'' tests/models/manifest.json | sort > /legion/scratch/tmp/b3-models.dl3Gje/m-delivery-evidence/manifest-selectors.txt) || exit
  (set -o pipefail; jq -r '\''.[] | select(.runner == "models" and (.selector | startswith("m-delivery "))) | .selector'\'' /legion/scratch/tmp/b3-models.dl3Gje/m-delivery-evidence/spec-checks.json | sort > /legion/scratch/tmp/b3-models.dl3Gje/m-delivery-evidence/spec-selectors.txt) || exit
  diff /legion/scratch/tmp/b3-models.dl3Gje/m-delivery-evidence/manifest-selectors.txt /legion/scratch/tmp/b3-models.dl3Gje/m-delivery-evidence/spec-selectors.txt
'
run biome "$biome" check tests/models/manifest.json --colors=off --max-diagnostics=none
run reads-match bash -c '
  used=$(cat /sys/fs/cgroup/memory/memory.usage_in_bytes) || exit
  printf "cgroup memory: %s bytes\n" "$used" >&2
  (( used <= 5368709120 )) || exit 125
  (set -o pipefail; go -C tools run ./models/cmd/models reads | diff - tests/models/reads.txt)
'

# Fresh archive, not the earlier authoring checkout; overlay the final files once.
baseline=''
prepare_replay() {
  baseline=$(bash "$evidence/replay-baseline.sh" --prepare) || return
  printf '%s\n' "$baseline" | tee "$evidence/baseline-path.txt"
}
run replay-prepare prepare_replay
if [[ -n $baseline && -d $baseline/packages/daemon/internal/daemon ]]; then
  run replay-baseline bash "$evidence/replay-baseline.sh" "$baseline"
  # A red baseline run is evidence only after the log shows actual model/code differences.
  # Compile/tool/fixture errors are never classified as behavioral findings by this script.
  run code-fault-apply git -C "$baseline" apply "$workspace/tests/models/role-delivery/faults/code-controller-identity-unchecked.patch"
  replay_negative() {
    memory_gate || return
    GOWORK="$baseline/go.work" LEGION_DELIVERY_MODEL_ROOT="$baseline/tests/models/role-delivery" go -C "$baseline/packages/daemon" test -trimpath -count=1 -v -timeout 8m -run '^TestRoleDeliveryModelAgreesWithTheCode$/controller_identity$' ./internal/daemon
  }
  run replay-negative replay_negative
fi

# These hashes describe exactly the files exercised by this batch, including formatted metadata.
find "$workspace/tests/models/role-delivery" -type f -print0 | sort -z | xargs -0 sha256sum > "$evidence/logs/model-sha256.txt"
sha256sum "$workspace/tests/models/manifest.json" "$workspace/tests/models/reads.txt" "$workspace/.dispatch/spec/m-delivery.yaml" "$evidence/replay.qnt" "$evidence/role_delivery_model_replay_test.go" "$evidence/role_delivery_model_paths_test.go" "$evidence/replay-baseline.sh" "$evidence/interfaces.md" "$evidence/check-all.sh" > "$evidence/logs/evidence-sha256.txt"
cat "$evidence/logs/status.tsv"
printf 'Nonzero historical replay results need inspection; no finding is inferred from an exit code alone.\n'
exit "$status"
