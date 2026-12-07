#!/usr/bin/env bash
# What an alone leg's run left behind: the stack's own server logs, in the leg's own log and
# copied into the one record directory the leg keeps, beside the sampler's two files the run
# already wrote there.
#
# Who runs it: .github/scripts/dispatch-browser-alone-suite.sh, after its run, which copies the
# record under the target's test outputs
# (.github/ci-notes/dispatch-browser.md#what-a-leg-keeps-after-its-run). It takes no argument:
# $RUNNER_TEMP is where the run wrote the run directory and the sampler's two files, which the
# suite sets to the test's own $TEST_TMPDIR.
#
# The shard legs' record is .github/scripts/dispatch-browser-shard-record.sh, a script of its own:
# a shard leg runs a file store beside its stacks, and collects its log too.
#
# Run from anywhere, with $RUNNER_TEMP set: .github/scripts/dispatch-browser-alone-record.sh
set -euo pipefail

echo "=== $RUNNER_TEMP ==="
ls -l "$RUNNER_TEMP"
echo "=== the stack's own logs (tail) ==="
for log in "$RUNNER_TEMP"/dispatch-e2e-run-*/worker-*/log/*.log; do
  [ -f "$log" ] || continue
  echo "--- $log"
  tail -30 "$log"
done
record="$RUNNER_TEMP/dispatch-e2e-record"
mkdir -p "$record/workers"
for log in "$RUNNER_TEMP"/dispatch-e2e-run-*/worker-*/log/*.log; do
  [ -f "$log" ] || continue
  worker=$(basename "$(dirname "$(dirname "$log")")")
  mkdir -p "$record/workers/$worker"
  cp "$log" "$record/workers/$worker/"
done
ls -lR "$record"
