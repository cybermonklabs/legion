#!/usr/bin/env bash
# usage: when-free.sh <name> <commit> <cmd file> <running job> <running job>: sends the run once one of the two jobs has ended, either way, then reads its result
set -uo pipefail; cd "$(dirname "$0")"
k="kubectl -n builds --context gke_theorem-agent-infra_us-central1_theorem-multikueue"
pids=()
for job in "$4" "$5"; do for c in complete failed; do ( $k wait "job/$job" --for=condition=$c --timeout=3000s >/dev/null 2>&1 ) & pids+=($!); done; done
wait -n "${pids[@]}"; kill "${pids[@]}" 2>/dev/null
running=0; for job in "$4" "$5"; do [ -z "$($k get job "$job" -o jsonpath='{.status.conditions[?(@.status=="True")].type}' | grep -oE 'Complete|Failed')" ] && running=$((running+1)); done
[ $running -lt 2 ] || { echo "both jobs still run: nothing sent"; exit 1; }
BODY=body-plain.sh CPUS=30 CPU_REQUEST=16 MEM=64Gi ./submit.sh "$1" "$2" empty.patch CMD="$(cat "$3")"
./watch.sh "$1"
