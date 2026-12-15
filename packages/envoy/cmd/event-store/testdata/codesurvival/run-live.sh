#!/usr/bin/env bash
# Runs TestCodeSurvivalLive against one ClickHouse replica of testdata/compose.yaml, which it
# starts under a project name of its own and removes, with its volumes, when it ends.
set -euo pipefail

cd "$(dirname "$0")/../.."
project="codesurvival-${RANDOM}-$$"
compose=(docker compose -p "$project" -f testdata/compose.yaml)
cleanup() {
  status=$?
  if (( status != 0 )); then "${compose[@]}" logs --no-color >&2 || true; fi
  "${compose[@]}" down --volumes
}
trap cleanup EXIT
"${compose[@]}" up -d first
first="$("${compose[@]}" port first 8123)"
# The suite's first statement is replicated DDL, which needs Keeper; `SELECT 1` answers before the
# replica has reached it, so the wait reads Keeper's root through the replica. Each try is bounded,
# because a replica that cannot reach Keeper holds that read for minutes before it refuses it.
ready=''
for _ in {1..90}; do
  if curl --fail --silent --max-time 5 --user test:test \
    --data-binary "SELECT count() FROM system.zookeeper WHERE path = '/'" "http://$first/" >/dev/null; then ready=1; break; fi
  sleep 1
done
if [[ -z "$ready" ]]; then echo "ClickHouse $first did not reach Keeper" >&2; exit 1; fi
run=(go test -tags eventstorelive -timeout 10m -run '^TestCodeSurvivalLive$' -count=1)
export CODESURVIVAL_CLICKHOUSE_URL="http://$first"
# On a runner, the go test events go where .github/actions/go-test-events-check reads them.
if [[ -n ${RUNNER_TEMP:-} ]]; then
  mkdir -p "$RUNNER_TEMP/go-test-events"
  events="$(mktemp --suffix=.jsonl "$RUNNER_TEMP/go-test-events/code-survival-XXXXXX")"
  "${run[@]}" -json . | tee "$events"
else
  "${run[@]}" -v .
fi
