#!/usr/bin/env bash
# Bazel hands this test the real programs, a private checkout and a PostgreSQL server.
set -euo pipefail
umask 077
[[ $# -ge 3 && $1 == --test ]] || { echo "usage: issue-create.sh --test <case> <driver runfile> [Go flags...]" >&2; exit 2; }
case_name=$2
driver=$3
shift 3
# Device login rejects a writable ancestor of its credential directory. The
# runner's shared scratch parent is writable; /tmp has the sticky bit.
private=$(mktemp -d /tmp/issue-create.XXXXXXXX)
trap 'rm -rf -- "$private"' EXIT
export TMPDIR=$private
root=${LEGION_TEST_CHECKOUT:?}
# shellcheck source=../../../../scripts/e2e/lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source=../../../../scripts/e2e/lib/print-log.sh
. "$root/scripts/e2e/lib/print-log.sh"
export DISPATCH_TEST_DATABASE_URL=${LEGION_TEST_PG_DSN:?} BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
export ISSUE_CREATE_BASE_BIN=$TEST_SRCDIR/${ISSUE_CREATE_BASE_BIN:?}
export ISSUE_CREATE_DISPATCH_BIN=$TEST_SRCDIR/${ISSUE_CREATE_DISPATCH_BIN:?}
export ISSUE_CREATE_BROKER_BIN=$TEST_SRCDIR/${ISSUE_CREATE_BROKER_BIN:?}
case $case_name in
  TestIssueCreateClientsLive)
    export ISSUE_CREATE_CLI_ROOT=$root
    export ISSUE_CREATE_OLD_CLI=$TEST_SRCDIR/${ISSUE_CREATE_OLD_CLI:?}
    export ISSUE_CREATE_WEB_DIST=$TEST_SRCDIR/${ISSUE_CREATE_WEB_DIST:?}
    export ISSUE_CREATE_CLIENTS_EVIDENCE_DIR=$TEST_TMPDIR/clients
    ISSUE_CREATE_CHROMIUM=$(cd "$root/packages/dispatch" && bun -e 'const { chromium } = await import("@playwright/test"); console.log(chromium.executablePath())')
    export ISSUE_CREATE_BROWSER_TMPDIR=$private
    export ISSUE_CREATE_CHROMIUM
    mkdir -p "$ISSUE_CREATE_CLIENTS_EVIDENCE_DIR"
    ;;
  TestIssueCreateReceiverLive)
    export ISSUE_CREATE_EVIDENCE_DIR=$TEST_TMPDIR/receiver
    mkdir -p "$ISSUE_CREATE_EVIDENCE_DIR"
    ;;
  *) exit 2 ;;
esac
cd "$root/packages/envoy/cmd/dispatch"
log=$TEST_TMPDIR/issue-create.log
status=0
# The remaining arguments are the driver's own, as its BUILD target
# carries them: -test.paniconexit0, which go test passes to each test binary.
"$TEST_SRCDIR/_main/bazel/go/wrapper.sh" "$TEST_SRCDIR/$driver" \
  "$@" -test.run "^$case_name\$" -test.timeout 12m >"$log" 2>&1 || status=$?
print_log "$log"
[ "$status" = 0 ] || exit "$status"
go_tests_passed "$log" "$case_name"
