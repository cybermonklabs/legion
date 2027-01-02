#!/usr/bin/env bash
# one-ts.sh <commit on origin> <base commit> <name> <test files of envoy-client...>: Biome on the changed files, types, and only these tests
cd /legion/scratch/tmp; export LEGION_REMOTE_TEST_OWN_ACCOUNT=1; C=$1; B=$2; N=$3; shift 3
F=$(git -C no diff --name-only --diff-filter=d "$B" "$C" -- packages/envoy-client | grep -E '\.(ts|json)$' | sed 's#^packages/envoy-client/##' | tr '\n' ' ')
"$LEGION_REMOTE_TEST" --ref "$C" --sh "/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /tmp/i.txt 2>&1 || { tail /tmp/i.txt; exit 1; }; cd packages/envoy-client; bun test $* --timeout 60000 > /tmp/t.txt 2>&1; c=\$?; tail -n 150 /tmp/t.txt; echo TESTS exit \$c; bunx biome check --diagnostic-level=warn --max-diagnostics=none $F; echo BIOME exit \$?; bun run typecheck; echo TYPES exit \$?" > "on-cluster-$N.log" 2>&1
grep -aE "error TS|(BIOME|TYPES|TESTS) exit|^ *[0-9]+ (pass|fail)|^\(fail|^Ran|lint/|format ━" "on-cluster-$N.log" | grep -v "running in" | cut -c1-220 | head -50
