#!/usr/bin/env bash
# The shard job's step of this name is .github/scripts/dispatch-browser-shard-record.sh, a
# script of its own: that job runs a file store beside its stacks, and collects its log too,
# while no store runs on this job's machine.
set -euo pipefail

root=${1:-$RUNNER_TEMP}
echo "=== $root ==="
ls -l "$root"
echo "=== the stack's own logs (tail) ==="
for log in "$root"/dispatch-e2e-run-*/worker-*/log/*.log; do
  [ -f "$log" ] || continue
  echo "--- $log"
  tail -30 "$log"
done
record="$root/dispatch-e2e-record"
mkdir -p "$record/workers"
for log in "$root"/dispatch-e2e-run-*/worker-*/log/*.log; do
  [ -f "$log" ] || continue
  worker=$(basename "$(dirname "$(dirname "$log")")")
  mkdir -p "$record/workers/$worker"
  cp "$log" "$record/workers/$worker/"
done
ls -lR "$record"
