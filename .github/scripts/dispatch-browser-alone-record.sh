#!/usr/bin/env bash
# What an alone leg's or the layout leg's run left behind: the stacks' own server logs, in the
# target's own log and copied into the record directory, beside the sampler's two files the run
# already wrote there.
#
# Who runs it: .github/scripts/dispatch-browser-alone-suite.sh, at its end, on every leg and not
# on a failed one alone (.github/ci-notes/dispatch-browser.md#what-the-alone-job-collects-after-a-run
# says why), with the directory the run wrote under as its one argument; the suite then keeps the
# record under the target's undeclared outputs.
#
# The shard job's script of this kind is .github/scripts/dispatch-browser-shard-record.sh, a
# script of its own: that job runs a file store beside its stacks, and collects its log too,
# while no store runs on the alone or layout job's machine.
#
#   .github/scripts/dispatch-browser-alone-record.sh <dir>
set -euo pipefail

root=${1:?dispatch-browser-alone-record.sh takes the directory the run wrote under}
echo "=== $root ==="
ls -l "$root"
echo "=== the stacks' own logs (tail) ==="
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
