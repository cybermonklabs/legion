#!/usr/bin/env bash
# usage: submit.sh <name> <base commit> <patch file> [<setting>=<value> ...]: job.sh, but its runner ends as soon as the pod runs. Read the result with result.sh.
set -euo pipefail; cd "$(dirname "$0")"; name=$1; mkdir -p "runs/$name"; : >"runs/$name/runner.log"
setsid bash ./job.sh "$@" >"runs/$name/submit.log" 2>&1 & pid=$!
for _ in $(seq 120); do sleep 3; grep -q 'runs the test' "runs/$name/runner.log" && break; kill -0 $pid 2>/dev/null || { tail -5 "runs/$name/submit.log" "runs/$name/runner.log"; exit 1; }; done
kill -9 -- -$pid 2>/dev/null || true
grep -ahoE 'legion-rt-[a-z0-9]+' "runs/$name/runner.log" | head -1 | tee "runs/$name/jobname"
