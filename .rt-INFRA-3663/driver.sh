#!/usr/bin/env bash
# INFRA-3663 #13415 driver leg: scratch runner, not for merge. Builds envoy-dispatch with test
# hooks, makes an empty database on the Job's PostgreSQL, runs parent-pull-requests.sh with the
# legs named in $1 (default installed), and counts its PASS:/FAIL: lines.
set -euo pipefail
cd "$(git -C "$(dirname "$0")" rev-parse --show-toplevel)"
legs=${1:-installed}
printf 'driver at %s, legs %s\n' "$(git rev-parse HEAD)" "$legs"
mkdir -p "$TMPDIR/bin" "$TMPDIR/ev"
go -C packages/envoy build -tags testhooks -o "$TMPDIR/bin/envoy-dispatch" ./cmd/dispatch
psql "$LEGION_TEST_PG_DSN" -v ON_ERROR_STOP=1 -c "create database parent_pull_requests"
u="${LEGION_TEST_PG_DSN%%\?*}"
set +e
DATABASE_URL="${u%/*}/parent_pull_requests?sslmode=disable" PARENT_PULL_REQUESTS_LEGS="$legs" \
  PARENT_PULL_REQUESTS_EVIDENCE_DIR="$TMPDIR/ev" DISPATCH_E2E_SERVER_BIN="$TMPDIR/bin/envoy-dispatch" \
  bash packages/dispatch/e2e/acceptance/parent-pull-requests.sh 2>&1 | tee "$TMPDIR/driver.log"
rc=${PIPESTATUS[0]}
set -e
pass=$(grep -c '^PASS:' "$TMPDIR/driver.log" || true)
fail=$(grep -c '^FAIL:' "$TMPDIR/driver.log" || true)
printf 'RESULT driver exit %d; PASS lines %s; FAIL lines %s\n' "$rc" "$pass" "$fail"
grep -E '^(PASS|FAIL):' "$TMPDIR/driver.log" | sed 's/^/RESULT row /' || true
ls -la "$TMPDIR/ev" || true
exit "$rc"
