#!/usr/bin/env bash
# What a shard leg's run left behind: the file store's log, the stacks' own server logs and each
# stack's Postgres log, in the job's own log where a reader of a failed row looks first, and copied
# into the one record directory the upload after it takes. A stack's Postgres log
# (`worker-<n>/postgres.log` of the run directory, e2e/harness-postgres.ts) holds every reset's own
# lines, `reset: <phase> …` with each phase's time and the rows each table held (e2e/seed.ts), and
# the plan auto_explain wrote of any statement of a reset that ran slow; the shard leg keeps its
# run's logs whether it passed or not (DISPATCH_E2E_KEEP_LOGS, dispatch-browser-shard-suite.sh), so
# the record holds them for a green leg too.
#
# Who runs it: the step "What the run left behind" of .github/workflows/dispatch-browser.yaml's
# shard job; .github/ci-notes/dispatch-browser.md#what-the-shard-job-collects-after-a-run says why
# it runs on every leg and not on a failed one alone. It takes
# no argument: $RUNNER_TEMP is where the browser step before it wrote the run directory, the
# sampler's two files and the store's log.
# The runner sets $RUNNER_TEMP for every step.
#
# The alone job's step of this name is .github/scripts/dispatch-browser-alone-record.sh, a
# script of its own: no file store runs on that job's machine, so it collects no store log.
#
# Run from anywhere, with $RUNNER_TEMP set: .github/scripts/dispatch-browser-shard-record.sh
# CI runs it in dispatch-browser.yaml's shard job, at the step "What the run left behind".
set -euo pipefail

echo "=== $RUNNER_TEMP ==="
ls -l "$RUNNER_TEMP"
echo "=== the file store's log (tail) ==="
tail -80 "$RUNNER_TEMP/weed.log" 2>/dev/null || echo "no weed log"
echo "=== the stacks' own logs (tail) ==="
for log in "$RUNNER_TEMP"/dispatch-e2e-run-*/worker-*/log/*.log; do
  [ -f "$log" ] || continue
  echo "--- $log"
  tail -30 "$log"
done
echo "=== each stack's Postgres log: the five slowest resets ==="
for log in "$RUNNER_TEMP"/dispatch-e2e-run-*/worker-*/postgres.log; do
  [ -f "$log" ] || continue
  echo "--- $log ($(grep -c 'reset: people and sessions' "$log" || true) resets)"
  # The last line of each reset names the whole block's time: `…; the block <ms> ms`.
  grep 'reset: people and sessions' "$log" |
    awk '{ for (i = 1; i < NF; i++) if ($i == "block") print $(i + 1), $0 }' |
    sort -n | tail -5 | cut -d' ' -f2- || true
done
record="$RUNNER_TEMP/dispatch-e2e-record"
mkdir -p "$record/workers"
[ ! -f "$RUNNER_TEMP/weed.log" ] || cp "$RUNNER_TEMP/weed.log" "$record/"
for log in "$RUNNER_TEMP"/dispatch-e2e-run-*/worker-*/log/*.log; do
  [ -f "$log" ] || continue
  worker=$(basename "$(dirname "$(dirname "$log")")")
  mkdir -p "$record/workers/$worker"
  cp "$log" "$record/workers/$worker/"
done
for log in "$RUNNER_TEMP"/dispatch-e2e-run-*/worker-*/postgres.log; do
  [ -f "$log" ] || continue
  worker=$(basename "$(dirname "$log")")
  mkdir -p "$record/workers/$worker"
  cp "$log" "$record/workers/$worker/"
done
ls -lR "$record"
