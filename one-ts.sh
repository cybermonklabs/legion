#!/usr/bin/env bash
# one-ts.sh <commit on origin> <base commit> <name> <test files of envoy-client...>: Biome on the changed files, types, and only these tests
cd /legion/scratch/tmp; export LEGION_REMOTE_TEST_OWN_ACCOUNT=1; C=$1; B=$2; N=$3; shift 3
F=$(git -C no diff --name-only --diff-filter=d "$B" "$C" -- packages | grep -E '\.(ts|json)$' | tr '\n' ' ')
T=$(git -C no diff --name-only --diff-filter=d "$B" "$C" -- packages | grep -E '\.ts$' | cut -d/ -f1,2 | sort -u | tr '\n' ' ')
"$LEGION_REMOTE_TEST" --out "on-cluster-$N.full" --ref "$C" --sh "/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /tmp/i.txt 2>&1 || { tail /tmp/i.txt; exit 1; }; cd packages/envoy-client; bun test $* --timeout 60000 > /tmp/t.txt 2>&1; c=\$?; tail -n 150 /tmp/t.txt; echo TESTS exit \$c; cd ../..; e=0; for p in $T; do (cd \$p && bunx biome check --diagnostic-level=warn --max-diagnostics=none \$(for f in $F; do case \$f in \$p/*) echo \${f#\$p/};; esac; done)) || e=1; done; echo BIOME exit \$e; e=0; for p in $T; do (cd \$p && bun run typecheck) || { echo \$p; e=1; }; done; echo TYPES exit \$e" > "on-cluster-$N.log" 2>&1
grep -aE "error TS|(BIOME|TYPES|TESTS) exit|^ *[0-9]+ (pass|fail)|\(fail\)|^error|at .*__tests__|^Ran|lint/|format ━" "on-cluster-$N.full" | grep -v "running in" | cut -c1-220 | head -60
