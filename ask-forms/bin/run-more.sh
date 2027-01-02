#!/usr/bin/env bash
# run-more.sh <commit> <log>: the packages that name graph_edges, ask_followers or a dropped table and are not in run-all.sh
set -uo pipefail
cd "$LEGION_WORKSPACE"
D=//packages/envoy/internal/dispatch
labels=(
  $D/api/tests/legion:legion_test
  $D/api/tests/sight:sight_test
  $D/api/tests/checks:checks_test
  $D/api/tests/conversations:conversations_test
  $D/api/tests/documents:documents_test
  $D/api/tests/inbox:inbox_test
  $D/api/tests/issues:issues_test
  $D/api/tests/requests:requests_test
  $D/api/tests/routes:routes_test
  $D/api/tests/search:search_test
  $D/api/tests/writes:writes_test
  $D/store:store_test_shard_25
  $D/asks:asks_test
  $D/asks:asks_answer_test
  $D/asks/rows:rows_test
  $D/api/going:going_test
  $D/asof:asof_test
  $D/goingplan:goingplan_test
  $D/inbox/integration:integration_test
  $D/outbox:outbox_test
  $D/outbox:outbox_natslive_test
  $D/sessionanswers:sessionanswers_test
  $D/blockwire:blockwire_test
  $D/architecture:architecture_test
  $D/startup:startup_test
)
args=(); for l in "${labels[@]}"; do args+=(--bazel "$l"); done
"$LEGION_REMOTE_TEST" --ref "$1" "${args[@]}" --cpus 30 --request-limits --no-timing --mem 80Gi --work-disk 96Gi --out "$2.full" > "$2" 2>&1
echo "exit $?"; tail -40 "$2" | cut -c1-250
