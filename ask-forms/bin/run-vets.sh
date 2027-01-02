#!/usr/bin/env bash
# run-vets.sh <commit> <log>: both vets of Envoy and of the daemon, which the architect needs before the train takes a join
set -uo pipefail
cd "$LEGION_WORKSPACE"; D=//packages/envoy/internal/dispatch
export GIT_CONFIG_COUNT=5 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_1=8m GIT_CONFIG_KEY_2=pack.windowMemory GIT_CONFIG_VALUE_2=16m GIT_CONFIG_KEY_3=core.packedGitLimit GIT_CONFIG_VALUE_3=128m GIT_CONFIG_KEY_4=core.packedGitWindowSize GIT_CONFIG_VALUE_4=8m
args=(); for l in //packages/envoy:go_vet_linux //packages/envoy:go_vet_darwin //packages/daemon:go_vet_e2e //packages/daemon:go_vet_darwin; do args+=(--bazel "$l"); done
"$LEGION_REMOTE_TEST" --ref "$1" "${args[@]}" --cpus 16 --request-limits --no-timing --mem 48Gi --work-disk 96Gi --out "$2.full" > "$2" 2>&1
echo "exit $?"; date -u +%H:%M:%SZ; grep -aE '^//\S+ .*(PASSED|FAILED|TIMEOUT|NO STATUS)|^ERROR|FAILED TO BUILD' "$2" | cut -c1-200 | tail -40; tail -12 "$2" | cut -c1-250
