#!/usr/bin/env bash
# The parent runs this batch after authoring. This script has not been run by its author.
root=/legion/scratch/tmp/infra-6266-mpod
evidence=/legion/scratch/tmp/b3-models.dl3Gje/m-pod-evidence
cd "$root" || exit 1
: "${TMPDIR:?set TMPDIR to the scratch volume}"
export GOCACHE=/legion/scratch/tmp/m-claim-go-build GOMODCACHE=/legion/scratch/tmp/m-claim-go-mod
export MODELS_TOOLS_DIR=/legion/scratch/tmp/legion-models-tools QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home
export GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1 MODELS_JAVA=0
export PATH="$MODELS_TOOLS_DIR/quint-0.35.0:$PATH"
mkdir -p "$evidence/checks" || exit 1
overall=0
headroom() {
  local memory
  read -r memory < /sys/fs/cgroup/memory/memory.usage_in_bytes
  if [ "$memory" -gt 5368709120 ]; then
    printf 'NOT RUN: shared memory is %s bytes, above 5 GiB\n' "$memory"
    return 75
  fi
}
run() {
  local label=$1 status
  shift
  printf '\ncommand: ' | tee "$evidence/checks/$label.log"
  printf '%q ' "$@" | tee -a "$evidence/checks/$label.log"
  printf '\n' | tee -a "$evidence/checks/$label.log"
  "$@" 2>&1 | tee -a "$evidence/checks/$label.log"
  status=${PIPESTATUS[0]}
  printf 'exit status: %s\n' "$status" | tee -a "$evidence/checks/$label.log"
  if [ "$status" -ne 0 ]; then overall=1; fi
  return "$status"
}
# Memory is checked before every Go command, including the Go model runner.
headroom || exit $?
run prepare-format /legion/scratch/tmp/m-claim-biome-2.5.15/node_modules/.bin/biome check --write tests/models/manifest.json --colors=off --max-diagnostics=none || exit "$?"
headroom || exit $?
run prepare-reads bash -c 'go -C tools run ./models/cmd/models reads | tee tests/models/reads.txt; exit "${PIPESTATUS[0]}"' || exit "$?"
headroom || exit $?
run validate go -C tools run ./models/cmd/models validate || exit "$?"
headroom || exit $?
# Pick a witness with no planted fault; typecheck/test still run every named Quint test.
run typecheck-tests go -C tools run ./models/cmd/models run m-pod --depth ci --property aPermittedStopRuns --stage typecheck --stage test --jobs 1 || exit "$?"
headroom || exit $?
run simulation go -C tools run ./models/cmd/models run m-pod --depth sim --seed 0x626603 --samples 1000 --steps 12 --jobs 1 --report "$evidence/sim.jsonl" --summary "$evidence/sim-summary.md" || exit "$?"
headroom || exit $?
cd "$root/packages/envoy" || exit 1
run spec-tree go run ./cmd/spec-check tree --dir ../../.dispatch/spec --allow-empty || exit "$?"
headroom || exit $?
printf 'command: go run ./cmd/spec-check checks --dir ../../.dispatch/spec --job formal-models\n' > "$evidence/checks/spec-checks.log"
go run ./cmd/spec-check checks --dir ../../.dispatch/spec --job formal-models 2> "$evidence/checks/spec-checks.stderr" | tee "$evidence/spec-checks.json"
status=${PIPESTATUS[0]}
cat "$evidence/spec-checks.json" "$evidence/checks/spec-checks.stderr" | tee -a "$evidence/checks/spec-checks.log"
printf 'exit status: %s\n' "$status" | tee -a "$evidence/checks/spec-checks.log"
if [ "$status" -ne 0 ]; then exit "$status"; fi
cd "$root" || exit 1
run selector-equality node "$evidence/selector-equality.mjs" "$root" "$evidence/spec-checks.json" || exit "$?"
run biome /legion/scratch/tmp/m-claim-biome-2.5.15/node_modules/.bin/biome check tests/models/manifest.json --colors=off --max-diagnostics=none || exit "$?"
headroom || exit $?
printf 'command: go -C tools run ./models/cmd/models reads | diff - tests/models/reads.txt\n' > "$evidence/checks/reads.log"
(go -C tools run ./models/cmd/models reads | diff - tests/models/reads.txt; statuses=("${PIPESTATUS[@]}"); if [ "${statuses[0]}" -ne 0 ]; then exit "${statuses[0]}"; fi; exit "${statuses[1]}") 2>&1 | tee -a "$evidence/checks/reads.log"
status=${PIPESTATUS[0]}
printf 'exit status: %s\n' "$status" | tee -a "$evidence/checks/reads.log"
if [ "$status" -ne 0 ]; then exit "$status"; fi
headroom || exit $?
# A historical behavioral red result is kept red. It is neither suppressed nor called a pass.
run baseline-replay bash "$evidence/replay-baseline.sh" "$root" run
printf 'batch exit status: %s\n' "$overall" | tee "$evidence/checks/status.log"
exit "$overall"
