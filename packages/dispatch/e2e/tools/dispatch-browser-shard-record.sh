#!/usr/bin/env bash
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
  grep -E 'INFRA9852_BOOT|dispatch: listening' "$log" || :
  tail -30 "$log"
done
echo "=== each stack's Postgres log: the five slowest resets ==="
reset_end='LOG:  reset: people and sessions'
for log in "$root"/dispatch-e2e-run-*/worker-*/postgres.log; do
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
  for log in "$stack"log/*.log "$stack"postgres.log; do
    [ -f "$log" ] || continue
    mkdir -p "$record/workers/$worker"
    cp "$log" "$record/workers/$worker/"
  done
done
ls -lR "$record"
