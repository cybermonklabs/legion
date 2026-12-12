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
EVENTSTORE_FIRST_URL="http://$first" EVENTSTORE_SECOND_URL="http://$second" EVENTSTORE_COMPOSE_PROJECT="$project" \
  go test -tags eventstorelive -timeout 12m -run '^TestReplicatedWriterAcceptance$' -count=1 -v .
