#!/usr/bin/env bash
# The checks of INFRA-8839's /proc readers change, run at the PR head (the working directory):
# vet and the new tests, and each new test failing with its fix taken out. Not part of the PR.
set -uo pipefail
repo=$PWD
# The main the PR branch is rebased on, for the start reader's baseline.
MAIN_SHA=689380f45814a1d2a4be89f65c4ba67b2bbd81b6
step() { printf '\n== %s\n' "$*"; }

cd "$repo/packages/daemon" || exit 1
step "daemon go vet"
go vet ./internal/fault ./internal/launcher/... ./internal/memoryguard ./internal/subreaper ./internal/repocache ./internal/paneuser ./internal/leakguard ./internal/workspace ./internal/answer ./internal/runtime/tmux ./cmd/legion && echo "VET daemon: ok"
step "daemon go vet -tags e2e"
go vet -tags e2e ./internal/daemon ./internal/runtime/sandbox && echo "VET daemon e2e: ok"
step "fault tests"
go test -count=1 ./internal/fault -run 'TestAProcListingThatRepeatsANameGivesEachNameOnce|TestNoCodeOutsideABoundaryPolicyReadsItsCodes|TestTheProcPolicyReadsEachStatALiveDyingAndDeadProcessGives' -v 2>&1 | grep -E '^(--- |ok|FAIL|panic)'
step "fault test, the de-duplication taken out"
sed -i 's/return slices.CompactFunc(entries, .*/return entries/; s/^\treturn slices.Compact(names)$/\treturn names/' internal/fault/proc.go
git diff --stat -- internal/fault/proc.go
go test -count=1 ./internal/fault -run TestAProcListingThatRepeatsANameGivesEachNameOnce 2>&1 | grep -vE '^\s*$' | tail -6
git checkout -- internal/fault/proc.go
step "memoryguard group, subreaper, repocache, paneuser tests"
go test -count=1 ./internal/memoryguard -run 'Group' 2>&1 | tail -3
go test -count=1 ./internal/subreaper ./internal/repocache 2>&1 | tail -3

cd "$repo/packages/envoy" || exit 1
step "envoy go vet"
go vet ./cmd/cipher ./loadtest && echo "VET envoy: ok"
cd "$repo/packages/envoy/infra" || exit 1
step "buckets tests"
go vet ./buckets && go test -count=1 ./buckets -run 'TestTheHostQuery|TestThisMachineIsQueriedHereWithNoSSH' -v 2>&1 | grep -E '^(--- |ok|FAIL|panic)'
step "buckets test, the de-duplication taken out"
sed -i 's/\[ "\$d" != "\$l" \] || continue; l=\$d; //' buckets/buckets.go
git diff --stat -- buckets/buckets.go
go test -count=1 ./buckets -run TestTheHostQueryReadsAProcessTheListingRepeatsOnce 2>&1 | grep -vE '^\s*$' | tail -6
git checkout -- buckets/buckets.go

cd "$repo" || exit 1
step "gofmt"
gofmt -l packages/daemon packages/envoy | grep -v '/testdata/' ; echo "gofmt listed the files above (none: clean)"
step "bun install"
bun install --frozen-lockfile >/dev/null 2>&1 && echo "bun install: ok"
cd "$repo/packages/pi-legion" || exit 1
step "stall-evidence tests"
bun test src/stall-evidence.test.ts 2>&1 | grep -E '^\(fail\)| pass$| fail$|^Ran '
step "stall-evidence test, the de-duplication taken out"
sed -i 's/\[\.\.\.new Set(await readdir(procRoot))\]/await readdir(procRoot)/' src/stall-evidence.ts
git diff --stat -- src/stall-evidence.ts
bun test src/stall-evidence.test.ts -t 'names each pid twice' 2>&1 | grep -E '^\(fail\)|^\(pass\)|Expected|Received| pass$| fail$'
git checkout -- src/stall-evidence.ts
step "typecheck pi-legion"
bun run typecheck 2>&1 | tail -5; echo "exit ${PIPESTATUS[0]}"
cd "$repo/packages/claude-envoy" && step "typecheck claude-envoy" && { bun run typecheck 2>&1 | tail -5; echo "exit ${PIPESTATUS[0]}"; }
cd "$repo/packages/envoy-client" && step "typecheck envoy-client" && { bun run typecheck 2>&1 | tail -5; echo "exit ${PIPESTATUS[0]}"; }
cd "$repo" || exit 1
step "biome"
bunx biome check packages/claude-envoy/tests/codex-shared.test.ts packages/envoy-client/src/__tests__/process-group.test.ts packages/pi-legion/scripts/skill-scenarios/visible-world.ts packages/pi-legion/src/stall-evidence.ts packages/pi-legion/src/stall-evidence.test.ts scripts/e2e/lib/live-stop-claude.ts 2>&1 | tail -8
step "python"
python3 -m py_compile scripts/e2e/lib/as-role.py scripts/e2e/lib/pack-memory-peak.py scripts/e2e/lib/pane-stub.py && echo "py_compile: ok"
step "shell"
shells=(.github/scripts/ci-leg.test.sh scripts/e2e/role-profile-tmux.sh scripts/e2e/shared-review-kind.sh packages/envoy/loadtest/cluster/cluster.test.sh scripts/e2e/lib/leftovers.sh scripts/e2e/lib/process-tree.sh scripts/e2e/lib/rig.sh packages/envoy/loadtest/stack.sh packages/daemon/docker/githooks/prepush-check packages/envoy/loadtest/restart-step.sh scripts/e2e/repository-cache-burst-probe.sh packages/envoy/deploy/scripts/autodeploy_test_env.sh packages/envoy/scripts/project-secrets-check.test.sh)
bash -n "${shells[@]}" && echo "bash -n: ok"
if command -v shellcheck >/dev/null; then
  shellcheck "${shells[@]}" 2>&1 | tail -20
  echo "shellcheck exit ${PIPESTATUS[0]}"
fi
step "project-secrets-check test, whose run_processes now goes through sort -un"
bash packages/envoy/scripts/project-secrets-check.test.sh 2>&1 | grep -E '^FAIL|project-secrets-check.test:'
echo "exit ${PIPESTATUS[0]}"
step "e2e lib tests of the changed walks, and the start reader's line-pinned refusals"
bun test --timeout 200000 scripts/e2e/lib/leftovers.test.ts scripts/e2e/lib/unread-proc.test.ts scripts/e2e/lib/start-settings.test.ts 2>&1 | grep -E '^\(fail\)|^error:|^\s*[-+] |Expected|Received| pass$| fail$|^Ran '
echo "exit ${PIPESTATUS[0]}"
step "the start reader's test with main's shell files, the baseline"
pinned=(scripts/e2e/shared-review-kind.sh scripts/e2e/lib/leftovers.sh scripts/e2e/lib/process-tree.sh scripts/e2e/lib/rig.sh scripts/e2e/repository-cache-burst-probe.sh scripts/e2e/lib/start-settings.test.ts)
if git fetch -q --depth=1 https://github.com/cybermonklabs/legion.git "$MAIN_SHA"; then
  git checkout FETCH_HEAD -- "${pinned[@]}"
  git diff --stat HEAD -- "${pinned[@]}"
  bun test --timeout 200000 scripts/e2e/lib/start-settings.test.ts 2>&1 | grep -E '^\(fail\)|^error:|^\s*[-+] |Expected|Received| pass$| fail$|^Ran '
  echo "exit ${PIPESTATUS[0]}"
  git checkout HEAD -- "${pinned[@]}"
else
  echo "fetch of main $MAIN_SHA failed: no baseline"
fi
step "done"
