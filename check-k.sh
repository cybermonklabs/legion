#!/usr/bin/env bash
# check-k.sh <commit on origin> <base commit> <name>: Biome on the changed files, types, native and host tests of envoy-client on the cluster
cd /legion/scratch/tmp; export LEGION_REMOTE_TEST_OWN_ACCOUNT=1
F=$(git -C no diff --name-only --diff-filter=d "$2" "$1" -- packages/envoy-client | grep -E '\.(ts|json)$' | sed 's#^packages/envoy-client/##' | tr '\n' ' ')
"$LEGION_REMOTE_TEST" --ref "$1" --sh "/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /tmp/i.txt 2>&1 || { tail /tmp/i.txt; exit 1; }; cd packages/envoy-client; bunx biome check --diagnostic-level=warn --max-diagnostics=none $F; echo BIOME exit \$?; bun run typecheck; echo TYPES exit \$?; bun test src/__tests__/native- src/host/session-mail src/host/session-transport src/host/records --timeout 60000 > /tmp/t.txt 2>&1; c=\$?; grep -E '^\(fail|^error|^ *[0-9]+ (pass|fail)|^Ran' /tmp/t.txt | head -60; echo TESTS exit \$c" > "on-cluster-$3.log" 2>&1
grep -aE "error TS|(BIOME|TYPES|TESTS) exit|^ *[0-9]+ (pass|fail)|^\(fail|^Ran|lint/|format ━|Checked" "on-cluster-$3.log" | grep -v "running in" | cut -c1-220 | head -40
