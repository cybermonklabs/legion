set -u
mkdir -p /work/out/live
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/out/live/bun.log 2>&1 || { tail -5 /work/out/live/bun.log; exit 9; }
echo "TMPDIR=${TMPDIR:-} $(stat -c %U:%a ${TMPDIR:-/tmp})"
env | grep -E 'NATS|PG|POSTGRES|TEST_OMP|DATABASE_URL' | sed -E 's#://([^:@/]+):[^@]*@#://\1:***@#'
export LEGION_OMP_PATH=${LEGION_TEST_OMP:-$(command -v omp)}
export LEGION_E2E_REPO_ROOT=$PWD LEGION_E2E_NATS_URL=${LEGION_TEST_NATS_URL:-nats://127.0.0.1:4222} LEGION_E2E_COMPOSED_EVIDENCE=/work/out/live
git config --global --add safe.directory '*'
go -C packages/daemon test -tags e2e -v -count=1 -timeout 50m -run '^(TestComposedWorkflowsOutsideRed|TestComposedOutsideGrantDeliversVerifiedClose|TestComposedOutsideScopedWakeReachesWorkerReceipt|TestComposedWorkflowReturnLifecycleLive|TestFrozenApprovedVersion\w+|TestHandoffRecordIdentityControls|TestGoalLive\w+|TestTheRoleHolderProofReadsTheHeadsRequestLine|TestQualifiedReferencesAcrossTwoDispatchBuilds|TestParentWaitsWithoutAChildInputLive)$' ./internal/daemon > /work/out/live/composed.log 2>&1
s=$?
grep -E '^(=== RUN|\s*--- (PASS|FAIL|SKIP)|FAIL|ok|PASS)' /work/out/live/composed.log | grep -E -- '---|^FAIL|^ok' | cut -c1-200
[ $s = 0 ] || grep -nE '_test.go:[0-9]+:' /work/out/live/composed.log | cut -c1-500 | tail -60
exit $s
