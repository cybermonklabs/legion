#!/usr/bin/env bash
# usage: after-both.sh <name> <commit> <cmd file> <running job> <running job>: sends the run once both jobs have ended, either way, then reads its result
set -uo pipefail; cd "$(dirname "$0")"
k="kubectl -n builds --context gke_theorem-agent-infra_us-central1_theorem-multikueue"
for job in "$4" "$5"; do
  ( $k wait "job/$job" --for=condition=complete --timeout=3000s >/dev/null 2>&1 ) & a=$!; ( $k wait "job/$job" --for=condition=failed --timeout=3000s >/dev/null 2>&1 ) & b=$!
  wait -n $a $b; kill $a $b 2>/dev/null
  [ -n "$($k get job "$job" -o jsonpath='{.status.conditions[?(@.status=="True")].type}' | grep -oE 'Complete|Failed')" ] || { echo "$job still runs: nothing sent"; exit 1; }
done
BODY=body-plain.sh CPUS=30 CPU_REQUEST=16 MEM=64Gi ./submit.sh "$1" "$2" empty.patch CMD="$(cat "$3")" 2>&1 | grep -m1 legion-rt
./watch.sh "$1" | head -3; tail -c 5000 "runs/$1/art/out/cmd.log"
