#!/usr/bin/env bash
# Run only while holding the parent's serialized Go/check slot.
# Each acceptance command runs once, sequentially, with independent output and exit-status files.
workspace=$(realpath "${1:-/legion/scratch/tmp/infra-6266-mfold}") || exit 2
evidence=$(dirname "$(realpath "$0")") || exit 2
cd "$workspace" || exit 2
export TMPDIR=${TMPDIR:-/legion/scratch/tmp}
export GOCACHE=/legion/scratch/tmp/m-claim-go-build
export GOMODCACHE=/legion/scratch/tmp/m-claim-go-mod
export MODELS_TOOLS_DIR=/legion/scratch/tmp/legion-models-tools
export QUINT_HOME="$MODELS_TOOLS_DIR/quint-home"
export PATH="$MODELS_TOOLS_DIR/quint-0.35.0:$PATH"
export GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1
unset GOWORK
printf '%s\n' 'GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1' >"$evidence/check-environment.log"
printf 'command\texit\n' >"$evidence/check-status.tsv"
result=0
memory_guard() {
 local usage
 if [[ -r /sys/fs/cgroup/memory/memory.usage_in_bytes ]]; then
  read -r usage </sys/fs/cgroup/memory/memory.usage_in_bytes
  if (( usage > 5368709120 )); then printf 'NOT RUN: cgroup memory %s exceeds 5 GiB.\n' "$usage" >&2; return 75; fi
 fi
}
run() {
 local label=$1 status
 shift
 printf '%q ' "$@" >"$evidence/$label.command"
 printf '\n' >>"$evidence/$label.command"
 cat "$evidence/$label.command"
 if [[ $1 == go || $label == reads-match ]]; then
  if ! memory_guard; then
   printf 'NOT RUN: shared memory guard.\n' >"$evidence/$label.log"
   printf '%s\t75\n' "$label" >>"$evidence/check-status.tsv"
   result=1; return 75
  fi
 fi
 "$@" >"$evidence/$label.stdout.log" 2>"$evidence/$label.stderr.log"
 status=$?
 cat "$evidence/$label.stdout.log" "$evidence/$label.stderr.log" | tee "$evidence/$label.log"
 printf '%s\t%s\n' "$label" "$status" | tee -a "$evidence/check-status.tsv"
 if (( status != 0 )); then result=1; fi
 return "$status"
}
# Preparation, before the last file edit and before all named acceptance checks. This is the
# canonical generator, not a hand-maintained approximation of reads.txt.
if run prepare-reads go -C tools run ./models/cmd/models reads; then
 cp "$evidence/prepare-reads.stdout.log" tests/models/reads.txt || exit 2
else
 exit "$?"
fi
run validate go -C tools run ./models/cmd/models validate || exit "$?"
run ci-typecheck-test go -C tools run ./models/cmd/models run m-fold --depth ci --property anEmptyHeadReopenKeepsTheHead --stage typecheck --stage test --jobs 1 || exit "$?"
run simulation go -C tools run ./models/cmd/models run m-fold --depth sim --seed 0x626604 --samples 1000 --steps 34 --jobs 1 --report "$evidence/sim.jsonl" --summary "$evidence/sim-summary.md" || exit "$?"
run spec-tree go -C packages/envoy run ./cmd/spec-check tree --dir ../../.dispatch/spec --allow-empty || exit "$?"
run spec-checks go -C packages/envoy run ./cmd/spec-check checks --dir ../../.dispatch/spec --job formal-models || exit "$?"
selectors_equal() {
 jq -r '.models[] | select(.id == "m-fold") | .properties[] | "m-fold " + .name' tests/models/manifest.json | sort >"$evidence/manifest-selectors.txt"
 local codes=("${PIPESTATUS[@]}")
 if (( codes[0] != 0 || codes[1] != 0 )); then return 1; fi
 jq -r '.[] | select(.runner == "models" and (.selector | startswith("m-fold "))) | .selector' "$evidence/spec-checks.stdout.log" | sort >"$evidence/spec-selectors.txt"
 codes=("${PIPESTATUS[@]}")
 if (( codes[0] != 0 || codes[1] != 0 )); then return 1; fi
 diff "$evidence/manifest-selectors.txt" "$evidence/spec-selectors.txt"
}
run spec-selectors selectors_equal || exit "$?"
run biome /legion/scratch/tmp/m-claim-biome-2.5.15/node_modules/.bin/biome check tests/models/manifest.json --colors=off --max-diagnostics=none || exit "$?"
run reads-match bash -c '(set -o pipefail; go -C tools run ./models/cmd/models reads | diff - tests/models/reads.txt)' || exit "$?"
run historical-replay bash "$evidence/replay-baseline.sh" "$workspace" all
printf 'Final check-batch exit status: %d\n' "$result"
exit "$result"
