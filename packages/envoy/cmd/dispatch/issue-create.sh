#!/usr/bin/env bash
# Bazel hands this test the real programs, a private checkout and a PostgreSQL server.
set -euo pipefail
umask 077
root=${LEGION_TEST_CHECKOUT:?}
# shellcheck source=../../../../scripts/e2e/lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source=../../../../scripts/e2e/lib/print-log.sh
. "$root/scripts/e2e/lib/print-log.sh"
export DISPATCH_TEST_DATABASE_URL=${LEGION_TEST_PG_DSN:?} BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
export ISSUE_CREATE_BASE_BIN=$TEST_SRCDIR/${ISSUE_CREATE_BASE_BIN:?}
export ISSUE_CREATE_DISPATCH_BIN=$TEST_SRCDIR/${ISSUE_CREATE_DISPATCH_BIN:?}
export ISSUE_CREATE_BROKER_BIN=$TEST_SRCDIR/${ISSUE_CREATE_BROKER_BIN:?}
export ISSUE_CREATE_EVIDENCE_DIR=$TEST_TMPDIR/receiver
mkdir -p "$ISSUE_CREATE_EVIDENCE_DIR"
cd "$root/packages/envoy/cmd/dispatch"
log=$TEST_TMPDIR/issue-create.log
status=0
"$TEST_SRCDIR/${ISSUE_CREATE_DRIVER:?}" -test.v -test.run "^$1\$" -test.timeout 12m >"$log" 2>&1 || status=$?
print_log "$log"
[ "$status" = 0 ] || exit "$status"
go_tests_passed "$log" "$1"
