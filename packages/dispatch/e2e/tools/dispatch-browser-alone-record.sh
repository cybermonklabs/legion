#!/usr/bin/env bash
# What an alone leg's or the layout leg's run left behind: the stacks' own server logs, in the
# job's own log and copied into the one record directory the upload after it takes, beside the
# sampler's two files the browser step already wrote there.
#
# Who runs it: the step "What the run left behind" of .github/workflows/dispatch-browser.yaml's
# alone and layout jobs, on every leg and not on a failed one alone: a green leg's logs say what
# the stack's servers did while the clock was read, and the sampler's readings say whether the
# machine was quiet while it measured. It takes no argument: $RUNNER_TEMP is where the browser
# step before it wrote the run directory and the sampler's two files.
# The runner sets $RUNNER_TEMP for every step.
#
# An alone or layout target that RUNNER_TEMP does not reach writes both under a short directory of
# its own in /tmp instead, and runs this script itself at its end with that directory as its one
# argument (dispatch-browser-alone-suite.sh), so the record holds the same files.
#
# The shard job's step of this name is packages/dispatch/e2e/tools/dispatch-browser-shard-record.sh, a
# script of its own: that job runs a file store beside its stacks, and collects its log too,
# while no store runs on the alone or layout job's machine.
#
# Run from anywhere, with $RUNNER_TEMP set: packages/dispatch/e2e/tools/dispatch-browser-alone-record.sh
#   or with the directory the run wrote under: packages/dispatch/e2e/tools/dispatch-browser-alone-record.sh <dir>
# CI runs it in dispatch-browser.yaml's alone and layout jobs, at the step "What the run left behind".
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
