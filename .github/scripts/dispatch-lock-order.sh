#!/usr/bin/env bash
# usage: dispatch-lock-order.sh, from the repository root, with DISPATCH_TEST_DATABASE_URL set.
# Runs the tests that take Dispatch's advisory locks through the registry with the lock-order
# recorder on (storetest turns it on from DISPATCH_LOCK_ORDER_RECORD), then the registry's order
# tests over their records, then the same order test over the records plus one planted inversion,
# which must fail. It exits non-zero where a test fails or the planted inversion passes.
set -euo pipefail

: "${DISPATCH_TEST_DATABASE_URL:?the Postgres of the run}"
cd packages/envoy
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:-$(mktemp -d)}
export DISPATCH_LOCK_ORDER_RECORD=${DISPATCH_LOCK_ORDER_RECORD:-$outputs/lock-order-records}
mkdir -p "$DISPATCH_LOCK_ORDER_RECORD"

LOCK_ORDER_TESTS=(
  internal/dispatch/access/group_delete_race_test.go
  internal/dispatch/access/project_lock_test.go
  internal/dispatch/api/tests/checks/results_owner_lock_test.go
  internal/dispatch/api/tests/inbox/inbox_read_test.go
  internal/dispatch/api/tests/issues/issue_cross_project_dependencies_test.go
  internal/dispatch/api/tests/issues/issue_dependencies_test.go
  internal/dispatch/api/tests/legion/legion_outage_test.go
  internal/dispatch/api/tests/projects/rank_across_projects_test.go
  internal/dispatch/api/tests/projects/rank_test.go
  internal/dispatch/api/tests/rest/item_row_owner_lock_test.go
  internal/dispatch/api/tests/routes/route_owner_lock_test.go
  internal/dispatch/api/tests/search/command_bar_runs_test.go
  internal/dispatch/boardrank/boardrank_test.go
  internal/dispatch/boardrank/lock_waits_test.go
  internal/dispatch/dashboard/dashboard_test.go
  internal/dispatch/delivery/deploys_test.go
  internal/dispatch/delivery/intake_push_test.go
  internal/dispatch/delivery/window_github_readiness_fence_test.go
  internal/dispatch/delivery/window_github_readiness_test.go
  internal/dispatch/docs/settlement_copy_lock_test.go
  internal/dispatch/events/broker_test.go
  internal/dispatch/goingrun/goingrun_test.go
  internal/dispatch/mergewindow/stack_lending_test.go
  internal/dispatch/prioritystore/prioritystore_test.go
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

binaries=()
for pkg in $(printf '%s\n' "${LOCK_ORDER_TESTS[@]}" | xargs -n1 dirname | sort -u); do
  files=()
  for file in "${LOCK_ORDER_TESTS[@]}"; do
    [ "$(dirname "$file")" != "$pkg" ] || files+=("$file")
  done
  run=$(tests_of "${files[@]}")
  go test -tags testhooks -count=1 -timeout 30m -run "$run" "./$pkg"
  binaries+=("$(basename "$pkg").test")
done

order_tests='^(TestTheLockOrderHasNoCycle|TestEveryRecordedEdgeFollowsThePublishedOrder|TestEveryKnownCycleStillOccurs)$'
DISPATCH_LOCK_ORDER_PACKAGES="${binaries[*]}" go test -tags testhooks -count=1 -v -run "$order_tests" ./internal/dispatch/store/advisorystore

planted=$(mktemp -d)
cp "$DISPATCH_LOCK_ORDER_RECORD"/*.jsonl "$planted"/
printf '%s\n' '{"takes":[{"class":"document-room","site":"planted"}],"held":[{"class":"spec-terms","site":"planted"}]}' >"$planted/planted-1.jsonl"
if DISPATCH_LOCK_ORDER_RECORD=$planted go test -tags testhooks -count=1 -run '^TestEveryRecordedEdgeFollowsThePublishedOrder$' ./internal/dispatch/store/advisorystore; then
  echo "dispatch-lock-order.sh: the order test passed over a planted document-room after spec-terms, which the published order forbids" >&2
  exit 1
fi
echo "dispatch-lock-order.sh: the order test refused the planted inversion, as it must"
