#!/usr/bin/env bash
# Runs the event store's live acceptance (acceptance_test.go, tag eventstorelive), and the history
# copy's (history_acceptance_test.go), on the stack of
# compose.yaml: two ClickHouse replicas and one Keeper, and a third replica that one case starts.
# Arguments go to go test after its own: -run '^TestLiveStackCases$/^within-table-order$' runs one
# case, -overlay <file> runs a mutant writer. EVENTSTORE_RATE_R names R for the cases sized from it
# when the rates case does not run in the same go test. Bazel runs it from the checkout, one target
# a test function (BUILD.bazel's live targets); there go test's -timeout ends five minutes before
# the target's deadline, so a hung case prints the dump that names it. The run prints its total time.
set -euo pipefail

cd "$(dirname "$0")/.."
started=$SECONDS
# Each run keeps its logs in a directory of its own: Keeper's log and snapshots (compose.yaml says
# why), one directory per case with each writer process's output and the case's notes,
# results.tsv with every case's outcome and duration, and the whole go test output. Under Bazel the
# directory is in the test's undeclared outputs, which Bazel keeps after the run (CI's leg with them).
logs="$(mktemp -d "${TEST_UNDECLARED_OUTPUTS_DIR:-${RUNNER_TEMP:-${TMPDIR:-/tmp}}}/event-store-acceptance-XXXXXX")"
echo "event-store acceptance logs: $logs" >&2
mkdir "$logs/keeper"
project="eventstore-${RANDOM}-$$"
export EVENTSTORE_LOG_DIR="$logs" EVENTSTORE_COMPOSE_PROJECT="$project" EVENTSTORE_KEEPER_DIR="$logs/keeper" \
  EVENTSTORE_UID="$(id -u)" EVENTSTORE_GID="$(id -g)"
compose=(docker compose -p "$project" -f testdata/compose.yaml --profile third)
cleanup() {
  status=$?
  if (( status != 0 )); then "${compose[@]}" logs --no-color --tail 200 >&2 || true; fi
  "${compose[@]}" down --volumes --remove-orphans || true
  echo "event-store live acceptance: exit ${status} after $((SECONDS - started)) s" >&2
}
trap cleanup EXIT
"${compose[@]}" up -d keeper first second
for service in first second; do
  endpoint="$("${compose[@]}" port "$service" 8123)"
  ready=''
  for _ in {1..120}; do
    if curl --fail --silent --user test:test "http://$endpoint/?query=SELECT%201" >/dev/null; then ready=1; break; fi
    sleep 1
  done
  if [[ -z "$ready" ]]; then echo "ClickHouse $service ($endpoint) did not start" >&2; exit 1; fi
done
# The history acceptance migrates its own Dispatch database: on the server DISPATCH_TEST_DATABASE_URL
# names, or else in CI's Postgres image, which it starts.
tests='^(TestLiveStatements|TestLiveNoLoss|TestLiveStackCases|TestLiveRates|TestHistoryAcceptance)$'
timeout=150m
# Under a Bazel target's deadline (bazel/sh/deadline.sh exports its end as LEGION_DEADLINE_END), the
# go test alarm comes five minutes before it, which leaves the build of the test binary and the
# cleanup above their time before the deadline's TERM. At least 1 s, as 0 turns the alarm off.
if [[ -n ${LEGION_DEADLINE_END:-} ]]; then
  left=$((LEGION_DEADLINE_END - $(date +%s) - 300))
  timeout="$((left > 0 ? left : 1))s"
fi
if [[ -n ${RUNNER_TEMP:-} ]]; then
  mkdir -p "$RUNNER_TEMP/go-test-events"
  events="$(mktemp --suffix=.jsonl "$RUNNER_TEMP/go-test-events/event-store-XXXXXX")"
  go test -json -tags eventstorelive -timeout "$timeout" -run "$tests" -count=1 "$@" . | tee "$events" "$logs/go-test.jsonl"
else
  go test -tags eventstorelive -timeout "$timeout" -run "$tests" -count=1 -v "$@" . | tee "$logs/go-test.log"
fi
