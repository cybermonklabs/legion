#!/usr/bin/env bash
# Evidence reproduction. Run only after the parent grants this pod's check slot.
: "${CLAIM_CHECK_SLOT_GRANTED:?request the check slot before running this script}"
: "${TMPDIR:?set TMPDIR to the issue scratch volume}"
root=/legion/workspaces/cybermonklabs/legion/infra-6266
out=$(dirname "$(realpath "$0")")
export GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1
export GOWORK=auto
export GOCACHE="$TMPDIR/m-claim-go-build" GOMODCACHE="$TMPDIR/m-claim-go-mod"
export MODELS_TOOLS_DIR="$TMPDIR/legion-models-tools"
export PATH="$MODELS_TOOLS_DIR/quint-0.35.0:$PATH" QUINT_HOME="$MODELS_TOOLS_DIR/quint-home"

memory() {
  local usage
  usage=$(cat /sys/fs/cgroup/memory/memory.usage_in_bytes) || return
  printf 'pod memory before command: %s bytes\n' "$usage"
  if (( usage > 5368709120 )); then
    printf 'Go command deferred: pod usage is above 5 GiB\n' >&2
    return 75
  fi
}
run() {
  local label=$1 status rendered
  shift
  printf -v rendered '%q ' "$@"
  printf '\nCOMMAND: %s\n' "$rendered" | tee "$out/$label.log"
  (cd "$root" && "$@") 2>&1 | tee -a "$out/$label.log"
  status=${PIPESTATUS[0]}
  printf 'exit status: %s\n' "$status" | tee -a "$out/$label.log"
  return "$status"
}
cd "$root" || exit 1
run format /legion/scratch/tmp/m-claim-biome-2.5.15/node_modules/.bin/biome check --write tests/models/manifest.json --colors=off --max-diagnostics=none || exit
memory || exit
run regenerate-reads bash -c 'go -C tools run ./models/cmd/models reads | tee tests/models/reads.txt; exit "${PIPESTATUS[0]}"' || exit
memory || exit
run reads bash -c '(set -o pipefail; go -C tools run ./models/cmd/models reads | diff - tests/models/reads.txt)' || exit
memory || exit
run validate go -C tools run ./models/cmd/models validate || exit
smoke=/legion/scratch/tmp/m-claim-parent-smoke.1hil4U
cp "$root/packages/daemon/internal/supervise/claimmodel/protocol.qnt" "$root/packages/daemon/internal/supervise/claimmodel/scenarios.qnt" "$smoke/" || exit
for pair in backoff:backoff_smoke failure-fields:failure_fields_smoke fresh-session:fresh_request_smoke reraised-wake:reraised_wake_smoke unreadable-store:unreadable_store_smoke v2-red:v2_red; do
  file=${pair%%:*}
  module=${pair#*:}
  run "parent-$file" quint test "$smoke/$file.qnt" --main "$module" --seed 0x626601 --max-samples 1 || exit
done
v3red=/legion/scratch/tmp/m-claim-v3-red.WpNOeR
cp "$root/packages/daemon/internal/supervise/claimmodel/protocol.qnt" "$v3red/" || exit
run parent-v3-red quint test "$v3red/v3-red.qnt" --main v3_red --seed 0x626601 --max-samples 1 || exit
memory || exit
# Keep the full named-test stage: --property selects the runner check, not a reduced Quint
# test list. It includes the exact-time predecessor sentence and both R6 dead-wait regressions.
run scripted-tests go -C tools run ./models/cmd/models run m-claim --depth ci --property aRegisterIsRetried --stage typecheck --stage test --jobs 1 || exit
memory || exit
run sim go -C tools run ./models/cmd/models run m-claim --depth sim --seed 0x626601 --samples 1000 --steps 64 --jobs 1 --report "$out/sim.jsonl" --summary "$out/sim-summary.md" || exit
# Supplemental deployment-size sampling, not the manifest's deep entry: deep simulation and TLC
# both search deep.qnt/claim_deep, so simulated witnesses and faults back their TLC checks
# (manifest.SimulationBacked). This run samples sim.qnt/claim_sim at 64 generations and 128
# events over every hold the manifest currently names, each of which sim.qnt must declare.
simulation="$root/packages/daemon/internal/supervise/claimmodel/sim.qnt"
mapfile -t holds < <(node -e 'const fs = require("node:fs"); const model = JSON.parse(fs.readFileSync(process.argv[1], "utf8")).models.find(m => m.id === "m-claim"); for (const p of model.properties) if (p.kind === "hold") console.log(p.name);' "$root/tests/models/manifest.json") || exit
(( ${#holds[@]} > 0 )) || { printf 'no m-claim holds read from the manifest\n' >&2; exit 1; }
for hold in "${holds[@]}"; do
  grep -q "^  invariant $hold = core::$hold\$" "$simulation" || { printf 'sim.qnt does not declare hold %s\n' "$hold" >&2; exit 1; }
done
printf 'supplemental sampling checks %s holds\n' "${#holds[@]}"
run sim-deployment-holds quint run "$simulation" --main claim_sim --backend rust --n-threads 1 --seed 0x626601 --max-samples 10000 --max-steps 128 --invariants "${holds[@]}" || exit

memory || exit
run spec-tree go -C packages/envoy run ./cmd/spec-check tree --dir ../../.dispatch/spec --allow-empty || exit
memory || exit
run spec-checks go -C packages/envoy run ./cmd/spec-check checks --dir ../../.dispatch/spec --job formal-models || exit
run selectors node -e 'const fs = require("node:fs"); const assert = require("node:assert/strict"); const model = JSON.parse(fs.readFileSync("tests/models/manifest.json", "utf8")).models.find(m => m.id === "m-claim"); const want = model.properties.map(p => p.name).sort(); const text = fs.readFileSync(".dispatch/spec/m-claim.yaml", "utf8"); const got = Array.from(text.matchAll(/^  selector: m-claim (\w+)$/gm), m => m[1]).sort(); assert.deepEqual(got, want); console.log(`selectors: ${got.length} match manifest`);' || exit
run biome /legion/scratch/tmp/m-claim-biome-2.5.15/node_modules/.bin/biome check tests/models/manifest.json --colors=off --max-diagnostics=none || exit
run replay-format gofmt -w "$out/../claim_model_replay_test.go" || exit
memory || exit
run baseline-procedure bash "$out/../replay-baseline.sh" "$root" "$out"
