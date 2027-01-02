#!/usr/bin/env bash
# usage: codex.sh <commit> <running job> <running job>: runs the two Codex targets where there are user namespaces, once one of the two jobs has ended
set -uo pipefail; cd "$(dirname "$0")"; mkdir -p runs/codex
k="kubectl -n builds --context gke_theorem-agent-infra_us-central1_theorem-multikueue"; pids=()
for job in "$2" "$3"; do for c in complete failed; do ( $k wait "job/$job" --for=condition=$c --timeout=3000s >/dev/null 2>&1 ) & pids+=($!); done; done
wait -n "${pids[@]}"; kill "${pids[@]}" 2>/dev/null
"$LEGION_REMOTE_TEST" --ref "$1" --bazel //packages/daemon/cmd/legion:codex_child_shell_test --bazel //packages/daemon/cmd/legion:codex_guard_routing_test --grade-docker --out "$PWD/runs/codex/run.log" >runs/codex/runner.log 2>&1; code=$?
grep -ahE '^//|^Executed|--reattach-grade|PASSED|FAILED' runs/codex/run.log runs/codex/runner.log | sort -u | cut -c1-260 | tail -25; tail -5 runs/codex/runner.log | cut -c1-400; echo "exit $code"
