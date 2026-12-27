#!/usr/bin/env bash
set -euo pipefail

: "${DISPATCH_TEST_DATABASE_URL:?the Postgres of the run}"
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:-${RUNNER_TEMP:?a directory for the outputs of the step}}
export DISPATCH_LOCK_ORDER_RECORD=${DISPATCH_LOCK_ORDER_RECORD:-$outputs/lock-order-records}
events=$outputs/go-test-logs

LOCK_ORDER_TESTS=(
  internal/dispatch/access/group_delete_race_test.go
  internal/dispatch/access/project_lock_test.go
  internal/dispatch/api/access_reads_under_locks_close_authority_test.go
  internal/dispatch/api/access_reads_under_locks_close_open_test.go
  internal/dispatch/api/access_reads_under_locks_inbox_test.go
  internal/dispatch/api/access_reads_under_locks_parent_status_test.go
  internal/dispatch/api/access_reads_under_locks_pointers_test.go
  internal/dispatch/api/access_reads_under_locks_socket_test.go
  internal/dispatch/api/access_reads_under_locks_test.go
  internal/dispatch/api/command_bar_runs_test.go
  internal/dispatch/api/inbox_read_test.go
  internal/dispatch/api/issue_cross_project_dependencies_test.go
  internal/dispatch/api/issue_dependencies_test.go
  internal/dispatch/api/item_row_owner_lock_test.go
  internal/dispatch/api/legion_outage_test.go
  internal/dispatch/api/rank_across_projects_test.go
  internal/dispatch/api/rank_test.go
  internal/dispatch/api/results_owner_lock_test.go
  internal/dispatch/api/route_owner_lock_test.go
  internal/dispatch/api/spec_terms_lock_order_test.go
  internal/dispatch/boardrank/boardrank_test.go
  internal/dispatch/boardrank/lock_waits_test.go
  internal/dispatch/dashboard/dashboard_test.go
  internal/dispatch/delivery/deploys_test.go
  internal/dispatch/delivery/intake_push_test.go
  internal/dispatch/delivery/window_github_readiness_fence_test.go
  internal/dispatch/delivery/window_github_readiness_test.go
  internal/dispatch/docs/decision_step_lock_steps_test.go
  internal/dispatch/docs/settlement_copy_lock_test.go
  internal/dispatch/events/broker_test.go
  internal/dispatch/goingrun/goingrun_test.go
  internal/dispatch/mergewindow/stack_lending_test.go
  internal/dispatch/prioritystore/prioritystore_test.go
  internal/dispatch/store/ownerlock_kinds_test.go
)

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
