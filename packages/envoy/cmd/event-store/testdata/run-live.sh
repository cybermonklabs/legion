#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
project="eventstore-${RANDOM}-$$"
compose=(docker compose -p "$project" -f testdata/compose.yaml)
cleanup() {
  status=$?
  if (( status != 0 )); then "${compose[@]}" logs --no-color >&2 || true; fi
  "${compose[@]}" down --volumes
}
trap cleanup EXIT
"${compose[@]}" up -d
first="$("${compose[@]}" port first 8123)"
second="$("${compose[@]}" port second 8123)"
for endpoint in "$first" "$second"; do
  ready=''
  for _ in {1..60}; do
    if curl --fail --silent --user test:test "http://$endpoint/?query=SELECT%201" >/dev/null; then ready=1; break; fi
    sleep 1
  done
  if [[ -z "$ready" ]]; then echo "ClickHouse $endpoint did not start" >&2; exit 1; fi
done
# Each run keeps its logs in a directory of its own: one file per case and the whole go test output.
logs="$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/event-store-acceptance-XXXXXX")"
echo "event-store acceptance logs: $logs" >&2
export EVENTSTORE_LOG_DIR="$logs"
# The history acceptance migrates its own Dispatch database: on the server DISPATCH_TEST_DATABASE_URL
# names, or else in CI's Postgres image, which it starts.
tests='^(TestReplicatedWriterAcceptance|TestHistoryAcceptance)$'
if [[ -n ${RUNNER_TEMP:-} ]]; then
  mkdir -p "$RUNNER_TEMP/go-test-events"
  events="$(mktemp --suffix=.jsonl "$RUNNER_TEMP/go-test-events/event-store-XXXXXX")"
  EVENTSTORE_FIRST_URL="http://$first" EVENTSTORE_SECOND_URL="http://$second" EVENTSTORE_COMPOSE_PROJECT="$project" \
    go test -json -tags eventstorelive -timeout 12m -run "$tests" -count=1 . | tee "$events" "$logs/go-test.jsonl"
else
  EVENTSTORE_FIRST_URL="http://$first" EVENTSTORE_SECOND_URL="http://$second" EVENTSTORE_COMPOSE_PROJECT="$project" \
    go test -tags eventstorelive -timeout 12m -run "$tests" -count=1 -v . | tee "$logs/go-test.log"
fi
