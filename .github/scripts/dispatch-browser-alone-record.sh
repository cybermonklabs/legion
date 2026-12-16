#!/usr/bin/env bash
# What an alone target's run left behind: the stack's own server logs, in the target's log and
# copied into the record directory, beside the sampler's two files the run already wrote there.
#
# Who runs it: .github/scripts/dispatch-browser-alone-suite.sh, at the end of every alone target's
# run, passed or failed (.github/ci-notes/dispatch-browser.md#what-a-target-keeps-after-a-run says
# why), with the directory the run wrote under as its one argument. It writes the record at
# <dir>/dispatch-e2e-record, which the suite then keeps in Bazel's undeclared outputs.
#
# The group targets' counterpart is .github/scripts/dispatch-browser-shard-record.sh, a script of
# its own: a real-stack group runs a file store beside its stacks and collects its log too, while
# no store runs beside an alone target.
#
# Run from anywhere: .github/scripts/dispatch-browser-alone-record.sh <dir>
set -euo pipefail

root=${1:?usage: dispatch-browser-alone-record.sh <dir>, the directory the run wrote under}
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
