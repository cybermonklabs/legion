#!/usr/bin/env bash
# What an alone leg's or the layout leg's run left behind: the stacks' own server logs, in the
# test's own log and copied into the one record directory beside the sampler's two files, which
# the suite already wrote there.
#
# Who runs it: .github/scripts/dispatch-browser-alone-suite.sh, at the end of every run, passed or
# failed: a green leg's logs say what the stack's servers did while the clock was read, and the
# sampler's readings say whether the machine was quiet while it measured. Its one argument is the
# short directory the suite wrote the run directory and the sampler's two files under; the suite
# then keeps the record in the target's undeclared outputs.
#
# The shard job's script of this kind is .github/scripts/dispatch-browser-shard-record.sh, a
# script of its own: that job runs a file store beside its stacks, and collects its log too,
# while no store runs beside an alone or layout target's stack.
#
# Run from anywhere: .github/scripts/dispatch-browser-alone-record.sh <dir>
set -euo pipefail

[ "$#" -eq 1 ] || {
  echo "dispatch-browser-alone-record.sh takes the directory the run wrote under, got $# arguments" >&2
  exit 2
}
root=$1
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
