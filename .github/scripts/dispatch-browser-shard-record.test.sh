#!/usr/bin/env bash
# Tests for `dispatch-browser-shard-record.sh`: the record a shard leg uploads is what a reader of
# a failed row, or of a reset that ran slow, has after the runner is gone. Each case lays down a
# $RUNNER_TEMP shaped as the browser step leaves it - a run directory with each stack's server logs
# under worker-<n>/log/ and its Postgres log at worker-<n>/postgres.log, and the file store's log
# beside it - runs the script over it and reads what the record directory holds and what the
# script printed.
#
# NO CASE RUNS A BROWSER, A SUITE, A SERVER OR A NETWORK CALL: each one is files and the script.
#
# Run from anywhere: .github/scripts/dispatch-browser-shard-record.test.sh
# CI runs it in ci-job-test.yaml.
set -euo pipefail
# Every fixture is built inside `dir=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a directory that failed to build is used anyway
# and the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
record_script="$script_dir/dispatch-browser-shard-record.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name>: an empty $RUNNER_TEMP for one case. Echoes its path. A repeated name is refused
# here rather than surfacing as one case reading another's files.
fixture() {
  local dir="$work/$1"
  if [ -e "$dir" ]; then
    echo "two cases named $1" >&2
    return 1
  fi
  mkdir -p "$dir"
  echo "$dir"
}

# run_record <dir>: runs the script with that $RUNNER_TEMP, setting `out` to its combined output
# and `status` to its exit code. Not a subshell, so both survive the call.
run_record() {
  set +e
  out=$(RUNNER_TEMP="$1" "$record_script" 2>&1)
  status=$?
  set -e
}

# A reset's last line in a stack's Postgres log, as e2e/seed.ts raises it at LOG.
reset_line() { # reset_line <block ms>
  echo "2026-11-28 21:34:49.400 UTC [1529] LOG:  reset: people and sessions 1 ms; the block $1 ms"
}

echo "case: a leg of two stacks keeps each stack's server logs and its Postgres log"
dir=$(fixture two-stacks)
run="$dir/dispatch-e2e-run-abc123"
for worker in worker-0 worker-1; do
  mkdir -p "$run/$worker/log"
  echo "$worker dispatch says" > "$run/$worker/log/dispatch.log"
  {
    reset_line 40
    reset_line 73000
    reset_line 12
  } > "$run/$worker/postgres.log"
done
echo "weed says" > "$dir/weed.log"
run_record "$dir"
check "exits 0" "$(is "$status" 0)"
record="$dir/dispatch-e2e-record"
check "keeps worker-0's server log" "$(is "$(cat "$record/workers/worker-0/dispatch.log")" "worker-0 dispatch says")"
check "keeps worker-0's Postgres log whole" \
  "$(is "$(cat "$record/workers/worker-0/postgres.log")" "$(cat "$run/worker-0/postgres.log")")"
check "keeps worker-1's Postgres log whole" \
  "$(is "$(cat "$record/workers/worker-1/postgres.log")" "$(cat "$run/worker-1/postgres.log")")"
check "keeps the file store's log" "$(is "$(cat "$record/weed.log")" "weed says")"
check "counts each stack's resets" "$(contains "$out" "worker-0/postgres.log (3 resets)")"
check "prints the slowest reset last" \
  "$(is "$(grep -A3 'worker-1/postgres.log (3 resets)' <<<"$out" | tail -1)" "$(reset_line 73000)")"

echo "case: a Postgres log with no reset in it, as a stack that never ran a row leaves"
dir=$(fixture no-reset)
mkdir -p "$dir/dispatch-e2e-run-def456/worker-0/log"
echo "LOG:  database system is ready to accept connections" > "$dir/dispatch-e2e-run-def456/worker-0/postgres.log"
run_record "$dir"
check "exits 0" "$(is "$status" 0)"
check "says the stack ran no reset" "$(contains "$out" "worker-0/postgres.log (0 resets)")"
check "keeps the log anyway" "$(is "$(test -f "$dir/dispatch-e2e-record/workers/worker-0/postgres.log" && echo kept)" kept)"

echo "case: a leg whose run directory is gone, as a run that never started a stack leaves"
dir=$(fixture no-run)
run_record "$dir"
check "exits 0" "$(is "$status" 0)"
check "keeps no worker's log" "$(is "$(find "$dir/dispatch-e2e-record/workers" -type f | wc -l | tr -d ' ')" 0)"

summary "dispatch-browser-shard-record.sh"
