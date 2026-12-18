#!/usr/bin/env bash
# The step of //packages/envoy:dispatch_lock_order: the Dispatch server's concurrent write tests
# with the advisory-lock registry's recorder on, then every test of the registry's package
# (internal/dispatch/store/advisorystore): the tests of the lock order over what the write tests
# recorded (order_test.go), and the registry's key, row, migration and timer tests, which CI runs
# on each pull request that changes the server.
#
# Run from packages/envoy, with DISPATCH_TEST_DATABASE_URL naming a Postgres: a test leg's own,
# which the target inherits as an external test does. The registry writes one record file for
# each test binary into DISPATCH_LOCK_ORDER_RECORD, an empty directory under the test's undeclared
# outputs where it is unset, so a leg's evidence keeps each recorded edge and the writes that made
# it. LOCK_ORDER_TESTS is the one declaration of the concurrent write tests: every top-level test
# of each file runs, by name, one go test for each package, and the order tests then require a
# record file of each of those packages' test binaries (DISPATCH_LOCK_ORDER_PACKAGES), so a
# package whose tests stopped taking a lock through the registry fails rather than passing in
# silence. A file named here that is gone, or holds no test, fails the step. Each go test runs
# with -v, so the log names each test and its result, and keeps that log beside the records.
set -euo pipefail

: "${DISPATCH_TEST_DATABASE_URL:?the Postgres of the run}"
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:-${RUNNER_TEMP:?a directory for the outputs of the step}}
export DISPATCH_LOCK_ORDER_RECORD=${DISPATCH_LOCK_ORDER_RECORD:-$outputs/lock-order-records}
events=$outputs/go-test-logs

LOCK_ORDER_TESTS=(
  internal/dispatch/access/group_delete_race_test.go
  internal/dispatch/access/project_lock_test.go
  internal/dispatch/api/access_reads_under_locks_test.go
  internal/dispatch/api/inbox_read_test.go
  internal/dispatch/api/issue_cross_project_dependencies_test.go
  internal/dispatch/api/issue_dependencies_test.go
  internal/dispatch/api/item_row_owner_lock_test.go
  internal/dispatch/api/owner_lock_fleet_test.go
  internal/dispatch/api/rank_across_projects_test.go
  internal/dispatch/api/rank_test.go
  internal/dispatch/api/results_owner_lock_test.go
  internal/dispatch/api/route_owner_lock_test.go
  internal/dispatch/boardrank/boardrank_test.go
  internal/dispatch/boardrank/lock_waits_test.go
  internal/dispatch/events/broker_test.go
  internal/dispatch/prioritystore/prioritystore_test.go
  internal/dispatch/store/ownerlock_fleet_gate_test.go
  internal/dispatch/store/ownerlock_fleet_mark_test.go
  internal/dispatch/store/ownerlock_fleet_pause_role_test.go
  internal/dispatch/store/ownerlock_fleet_race_test.go
  internal/dispatch/store/ownerlock_fleet_registration_test.go
  internal/dispatch/store/ownerlock_fleet_test.go
  internal/dispatch/store/ownerlock_kinds_test.go
)

# tests_of prints the top-level tests of the files, as the anchored alternation -run takes, and
# fails on each file that is gone or holds no test: inside the $(...) that calls it, errexit is
# off, so each file is checked on its own rather than through one awk over all of them. A test is
# what go runs as one, read as go-tagged-tests.sh reads it: a `func TestXxx(` whose Xxx does not
# start with a lower-case letter, and never TestMain, which runs the package's tests and is none of
# them, so a file that holds only a TestMain fails too. Fuzz and Example functions are left out:
# go-tagged-tests.sh names them because no job but its own runs a tagged file's, and a file named
# here carries no build tag, so its package's own job runs them and this job runs its tests alone.
tests_of() {
  local file
  local program='
    /^func[[:space:]]+Test([^a-z][A-Za-z0-9_]*)?[[:space:]]*\(/ {
      name = $0
      sub(/^func[[:space:]]+/, "", name)
      sub(/[[:space:]]*\(.*$/, "", name)
      if (name != "TestMain") { print name }
    }'
  for file in "$@"; do
    [ -n "$(awk "$program" "$file")" ] || { echo "dispatch-lock-order.sh: $file is gone or holds no test" >&2; return 1; }
  done
  printf '^(%s)$\n' "$(awk "$program" "$@" | sort -u | paste -sd '|' -)"
}

mkdir -p "$events" "$DISPATCH_LOCK_ORDER_RECORD"
binaries=()
for pkg in $(printf '%s\n' "${LOCK_ORDER_TESTS[@]}" | xargs -n1 dirname | sort -u); do
  files=()
  for file in "${LOCK_ORDER_TESTS[@]}"; do
    [ "$(dirname "$file")" != "$pkg" ] || files+=("$file")
  done
  pattern=$(tests_of "${files[@]}")
  name=$(basename "$pkg")
  go test -count=1 -timeout 20m -v -run "$pattern" "./$pkg" 2>&1 | tee "$events/dispatch-lock-order-$name.log"
  binaries+=("$name.test")
done

DISPATCH_LOCK_ORDER_PACKAGES="${binaries[*]}" go test -count=1 -v ./internal/dispatch/store/advisorystore 2>&1 | tee "$events/dispatch-lock-order.log"
