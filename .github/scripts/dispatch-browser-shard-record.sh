#!/usr/bin/env bash
# What a shard leg's run left behind: the file store's log, the stacks' own server logs and each
# stack's Postgres log, in the job's own log where a reader of a failed row looks first, and copied
# into the one record directory the upload after it takes. A stack's Postgres log
# (`pg-<n>/postgres.log` of the run directory, e2e/harness-postgres.ts) holds every reset's own
# lines, `reset: <phase> …` with each phase's time and the rows each table held (e2e/reset.ts), and
# the plan auto_explain wrote of any statement of a reset that ran slow; the shard leg keeps its
# run's logs whether it passed or not (DISPATCH_E2E_KEEP_LOGS, dispatch-browser-shard-suite.sh), so
# the record holds them for a green leg too.
#
# dispatch-browser-shard-suite.sh runs this during target cleanup, after stopping its own
# file store. $RUNNER_TEMP is that target's private runtime directory, holding the stacks,
# sampler files, weed.log and weed.pid (PID and start ticks, diagnostic only after the run).
# The wrapper then moves the record into Bazel's cached test outputs; workflow upload steps
# restore that record rather than collecting live job files.
#
# A shard target that RUNNER_TEMP does not reach writes all of that under its own $TEST_TMPDIR
# instead, and runs this script itself at its end with that directory as its one argument
# (dispatch-browser-shard-suite.sh), so the record holds the same files.
#
# The alone job's step of this name is .github/scripts/dispatch-browser-alone-record.sh, a
# script of its own: no file store runs on that job's machine, so it collects no store log.
#
# Run from anywhere, with $RUNNER_TEMP set: .github/scripts/dispatch-browser-shard-record.sh
# Or pass the directory the run wrote under as the first argument. The wrapper calls this
# after both successful and failed runs.
set -euo pipefail

root=${1:-$RUNNER_TEMP}
echo "=== $root ==="
ls -l "$root"
echo "=== the file store's log (tail) ==="
tail -80 "$root/weed.log" 2>/dev/null || echo "no weed log"
echo "=== the stacks' own logs (tail) ==="
for log in "$root"/dispatch-e2e-run-*/worker-*/log/*.log; do
  [ -f "$log" ] || continue
  echo "--- $log"
  tail -30 "$log"
done
echo "=== each stack's Postgres log: the five slowest resets ==="
# A reset's last line is the server's own `LOG:  reset: people and sessions …; the block <ms> ms`
# (e2e/reset.ts, at the RAISE of that line). The pattern is the server's line and not the words
# alone: a login that may not stop them has the server write the whole reset block after each
# LOG line as its `STATEMENT:`, and that copy holds the RAISE's source, `RAISE LOG 'reset: people
# and sessions % ms; …`, which is no reset.
reset_end='LOG:  reset: people and sessions'
for log in "$root"/dispatch-e2e-run-*/pg-[0-9]*/postgres.log; do
  [ -f "$log" ] || continue
  echo "--- $log ($(grep -c "$reset_end" "$log" || true) resets)"
  grep "$reset_end" "$log" |
    awk '{ for (i = 1; i < NF; i++) if ($i == "block") print $(i + 1), $0 }' |
    sort -n | tail -5 | cut -d' ' -f2- || true
done
record="$root/dispatch-e2e-record"
mkdir -p "$record/workers"
[ ! -f "$root/weed.log" ] || cp "$root/weed.log" "$record/"
[ ! -f "$root/weed.pid" ] || cp "$root/weed.pid" "$record/"
if [ -f "$root/file-store-prepared" ]; then
  cp "$root/file-store-prepared" "$record/file-store-prepared.txt"
fi
for stack in "$root"/dispatch-e2e-run-*/worker-*/; do
  [ -d "$stack" ] || continue
  worker=$(basename "$stack")
  for log in "$stack"log/*.log; do
    [ -f "$log" ] || continue
    mkdir -p "$record/workers/$worker"
    cp "$log" "$record/workers/$worker/"
  done
done
for log in "$root"/dispatch-e2e-run-*/pg-[0-9]*/postgres.log; do
  [ -f "$log" ] || continue
  database=$(basename "$(dirname "$log")")
  worker="worker-${database#pg-}"
  mkdir -p "$record/workers/$worker"
  cp "$log" "$record/workers/$worker/"
done
ls -lR "$record"
