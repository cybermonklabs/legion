#!/usr/bin/env bash
# usage: watch.sh <name>: waits until the job that submit.sh sent has ended, either way, then reads its result
set -uo pipefail; cd "$(dirname "$0")"; job=$(cat "runs/$1/jobname")
k="kubectl -n builds --context gke_theorem-agent-infra_us-central1_theorem-multikueue"
( $k wait "job/$job" --for=condition=complete --timeout=3000s >/dev/null 2>&1; echo done ) & a=$!
( $k wait "job/$job" --for=condition=failed --timeout=3000s >/dev/null 2>&1; echo done ) & b=$!
wait -n $a $b; kill $a $b 2>/dev/null
for _ in 1 2 3; do ./result.sh "$1" && break; sleep 15; done
