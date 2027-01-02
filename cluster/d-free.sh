#!/usr/bin/env bash
# usage: d-free.sh <name> <commit> <patch> <cmd file> <running job> <running job>: sends the run once one of the two jobs has ended and fewer than two of the jobs in runs/*/jobname run, seen twice 45 seconds apart
set -uo pipefail; cd "$(dirname "$0")"
k="timeout 40 kubectl -n builds --context gke_theorem-agent-infra_us-central1_theorem-multikueue"
ended() { [[ "$($k get job "$1" -o jsonpath='{.status.conditions[?(@.status=="True")].type}' 2>&1)" =~ Complete|Failed|NotFound ]]; }
running() { local n=0 j; for j in $(cat runs/*/jobname | sort -u); do ended "$j" || n=$((n + 1)); done; echo $n; }
until ended "$5" || ended "$6"; do sleep 10; done
echo "$(date -u +%T) one of $5 $6 ended"
while :; do [ "$(running)" -lt 2 ] && sleep 45 && [ "$(running)" -lt 2 ] && break; sleep 10; done
echo "$(date -u +%T) sent, $(running) other jobs run"
BODY=body-plain.sh CPUS=${CPUS:-60} CPU_REQUEST=${CPU_REQUEST:-30} MEM=${MEM:-160Gi} ./submit.sh "$1" "$2" "$3" CMD="$(cat "$4")" 2>&1 | tail -3
