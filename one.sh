set -u
mkdir -p /work/out/live/evidence
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/out/live/bun.log 2>&1 || { tail -5 /work/out/live/bun.log; exit 9; }
export LEGION_OMP_PATH=${LEGION_TEST_OMP:-$(command -v omp)}
[ -n "${LEGION_TEST_PG_DSN:-}" ] || export LEGION_TEST_PG_DSN="${DISPATCH_TEST_DATABASE_URL:-}"
git config --global --add safe.directory '*'
export CHECK_STATES_EVIDENCE_DIR=/work/out/live/evidence
timeout 2400 bash scripts/e2e/check-states.sh < /dev/null > /work/out/live/check-states.log 2>&1
s=$?
echo "RESULT check-states exit=$s seconds=$SECONDS"
grep -nE '_test.go:[0-9]+:|--- (FAIL|PASS)|FAIL' /work/out/live/check-states.log | grep -v 'boot stages' | tail -60 | cut -c1-500
exit $s
