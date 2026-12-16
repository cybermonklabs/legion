#!/usr/bin/env bash
# Tests for `dispatch-browser-shard-record.sh`: the record a browser group target keeps is what a
# reader of a failed row, or of a reset that ran slow, has after the runner is gone. Each case lays
# down a $RUNNER_TEMP shaped as the run leaves it - a run directory with each stack's server logs
# under worker-<n>/log/ and its Postgres log at worker-<n>/postgres.log, and the file store's log
# beside it - runs the script over it and reads what the record directory holds and what the
# script printed.
#
# Record cases use files alone. The lifecycle companion at the end uses executable stand-ins and
# owned processes, never a browser, database, SeaweedFS or network call.
#
# Run from anywhere: .github/scripts/dispatch-browser-shard-record.test.sh
# CI runs this harness as a graph-selected Bazel test.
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

# A reset's last line in a stack's Postgres log, as e2e/reset.ts raises it at LOG.
reset_line() {
  echo "2026-11-28 21:34:$1.400 UTC [1529] LOG:  reset: people and sessions 1 ms; the block $2 ms"
}

# The copy of the reset block the server writes after a LOG line, as its `STATEMENT:`, where the
# login may not stop it (e2e/reset.ts): every line after the first starts with a tab, and one holds
# the source of the RAISE whose line `reset_line` writes.
statement_copy() {
  printf '%s\n' \
    "2026-11-28 21:34:$1.400 UTC [1529] STATEMENT:  DO \$\$" \
    $'\t      DECLARE' \
    $'\t        RAISE LOG \'reset: people and sessions % ms; the block % ms\', round(1000 * extract(epoch FROM clock_timestamp() - phase_start)),' \
    $'\t          round(1000 * extract(epoch FROM clock_timestamp() - reset_start));' \
    $'\t      END' \
    $'\t    $$'
}

echo "case: a leg of two stacks keeps each stack's server logs and its Postgres log"
dir=$(fixture two-stacks)
run="$dir/dispatch-e2e-run-abc123"
mkdir -p "$run/worker-0/log" "$run/worker-1/log"
echo "worker-0 dispatch says" > "$run/worker-0/log/dispatch.log"
echo "worker-1 dispatch says" > "$run/worker-1/log/dispatch.log"
# Seven resets, in neither the order of their times nor the order their times have as text, so a
# sort that is not numeric, a sort keyed on anything but the block's time and a count of other
# than five each print other lines than the five slowest in ascending order.
{
  reset_line 10 800
  statement_copy 10
  reset_line 11 3
  reset_line 12 73000
  reset_line 13 9
  reset_line 14 120
  reset_line 15 61000
  reset_line 16 5
  statement_copy 16
} > "$run/worker-0/postgres.log"
{
  reset_line 20 40
  reset_line 21 12
} > "$run/worker-1/postgres.log"
echo "weed says" > "$dir/weed.log"
run_record "$dir"
check "exits 0" "$(is "$status" 0)"
record="$dir/dispatch-e2e-record"
check "keeps worker-0's server log" "$(is "$(cat "$record/workers/worker-0/dispatch.log")" "worker-0 dispatch says")"
check "keeps worker-1's server log" "$(is "$(cat "$record/workers/worker-1/dispatch.log")" "worker-1 dispatch says")"
check "keeps worker-0's Postgres log whole" \
  "$(is "$(cat "$record/workers/worker-0/postgres.log")" "$(cat "$run/worker-0/postgres.log")")"
check "keeps worker-1's Postgres log whole" \
  "$(is "$(cat "$record/workers/worker-1/postgres.log")" "$(cat "$run/worker-1/postgres.log")")"
check "keeps the file store's log" "$(is "$(cat "$record/weed.log")" "weed says")"
check "counts the server's reset lines and no copy of the block" \
  "$(contains "$out" "worker-0/postgres.log (7 resets)")"
check "counts a stack of fewer resets" "$(contains "$out" "worker-1/postgres.log (2 resets)")"
slowest=$(printf '%s\n' "$(reset_line 13 9)" "$(reset_line 14 120)" "$(reset_line 10 800)" \
  "$(reset_line 15 61000)" "$(reset_line 12 73000)")
check "prints exactly the five slowest resets, the slowest last" \
  "$(is "$(grep -A5 'worker-0/postgres.log (7 resets)' <<<"$out" | tail -n +2)" "$slowest")"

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

echo "case: a shard target that names the directory its run wrote under, with no \$RUNNER_TEMP"
dir=$(fixture own-directory)
mkdir -p "$dir/dispatch-e2e-run-ghi789/worker-2/log"
echo "worker-2 dispatch says" > "$dir/dispatch-e2e-run-ghi789/worker-2/log/dispatch.log"
reset_line 30 7 > "$dir/dispatch-e2e-run-ghi789/worker-2/postgres.log"
set +e
out=$(env -u RUNNER_TEMP "$record_script" "$dir" 2>&1)
status=$?
set -e
check "exits 0" "$(is "$status" 0)"
check "keeps the stack's server log under that directory's record" \
  "$(is "$(cat "$dir/dispatch-e2e-record/workers/worker-2/dispatch.log")" "worker-2 dispatch says")"
check "reads that directory's Postgres log" "$(contains "$out" "worker-2/postgres.log (1 resets)")"
check "says it has no store log where the directory holds none" "$(contains "$out" "no weed log")"

# The existing native CI invocation of this harness also covers the target lifecycle.
bash "$script_dir/dispatch-browser-shard-suite.test.sh"

summary "dispatch-browser-shard-record.sh and the group runner's lifecycle"
