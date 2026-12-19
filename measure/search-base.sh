#!/usr/bin/env bash
# R4's statement proof, the base side: TestSearchAnswersMainsRowsOrderTotalAndReachable alone, at
# #9442's merge base, in a builds Job (legion-remote-test.sh --sh at that commit, this script from
# the measurement branch through --second-ref). At that base the API tests ran on the job's
# Postgres with `go test -race` (envoy-go-race-api), so the test runs that way here, on the Job's
# shared server, which logs every statement with its duration and bound parameters. The server's
# log is read out as measure/run.sh reads it. Never merged.
#
# Usage: bash "$RT_SECOND_ROOT/measure/search-base.sh" <out dir>
set -uo pipefail

out=$1
mkdir -p "$out"
{
  echo "commit $(git rev-parse HEAD)"
  echo "nproc $(nproc)"
  echo "cpu.max $(cat /sys/fs/cgroup/cpu.max 2> /dev/null || echo unread)"
  echo "started $(date -u +%FT%T.%3NZ)"
} | tee "$out/run.txt"

export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
export PGAPPNAME=search-oracle-base
status=0
(cd packages/envoy && go test -race -count=1 -timeout 70m -v \
  -run '^TestSearchAnswersMainsRowsOrderTotalAndReachable$' ./internal/dispatch/api) > "$out/test.log" 2>&1 || status=$?
echo "ended $(date -u +%FT%T.%3NZ) go test exit $status" | tee -a "$out/run.txt"
grep -a -E '^(--- (PASS|FAIL)|ok |FAIL)' "$out/test.log" | tail -5 | tee -a "$out/run.txt"

# The shared server's log: its files are in the PostgreSQL container's data directory, which this
# user cannot read, so the server reads them out, in pieces of 32 MiB.
if names=$(psql "$LEGION_TEST_PG_DSN" -XAt -c 'select name from pg_ls_logdir() order by name' 2> "$out/shared-log.err"); then
  mkdir -p "$out/shared-server"
  for name in $names; do
    size=$(psql "$LEGION_TEST_PG_DSN" -XAt -c "select size from pg_ls_logdir() where name = '$name'")
    : > "$out/shared-server/$name"
    offset=0
    while [ "$offset" -lt "$size" ]; do
      psql "$LEGION_TEST_PG_DSN" -XAt -c "select encode(pg_read_binary_file('log/$name', $offset, 33554432), 'base64')" |
        base64 -d >> "$out/shared-server/$name"
      offset=$((offset + 33554432))
    done
    echo "shared server log $name $(stat -c %s "$out/shared-server/$name") of $size bytes" | tee -a "$out/run.txt"
  done
else
  echo "shared server log not read: $(cat "$out/shared-log.err")" | tee -a "$out/run.txt"
fi
exit "$status"
