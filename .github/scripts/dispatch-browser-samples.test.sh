#!/usr/bin/env bash
# Tests for `dispatch-browser-samples.sh`: the sampler writes both files over this machine's
# own /proc, and the report reads those samples.
#
# Run from anywhere: .github/scripts/dispatch-browser-samples.test.sh
# CI runs it as //.github/scripts:dispatch_browser_samples_test, in a test leg of ci.yaml.
set -euo pipefail
# Every fixture is built inside `dir=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a directory that failed to build is used anyway
# and the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
samples_script="$script_dir/dispatch-browser-samples.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name>: an empty sample directory for one case, the shape $RUNNER_TEMP has when the
# sampler has not run yet. Echoes its path. A repeated name is refused here rather than
# surfacing as one case reading another's samples.
fixture() {
  local dir="$work/$1"
  if [ -e "$dir" ]; then
    echo "two cases named $1" >&2
    return 1
  fi
  mkdir -p "$dir"
  echo "$dir"
}

# run_report <dir> <title>: runs the reading over that case's samples, setting `out` to its
# combined output and `status` to its exit code. Not a subshell, so both survive the call.
run_report() {
  set +e
  out=$("$samples_script" report "$1" "$2" 2>&1)
  status=$?
  set -e
}

echo "case: the sampler writes both files, over this machine's own /proc"
# The sampler is started as the browser steps start it, left to complete its first tick,
# and killed as their trap kills it.
#
# It waits for the tick, not for a clock. A tick is one `ps` over every process of the machine
# and one awk over its lines, and on a loaded machine that is seconds: one tick's `ps` took 3.17 s
# at load 812 over 19,145 processes, so the 2 s this case slept once read the CPU file before
# its first line, and failed "the first CPU line of a tick is the machine's busy total" in 4 of 8
# runs. Nor does the first `machine` line mark a tick done: awk writes its lines through a block
# buffer, and a tick of that machine is 2,107 lines (42 KB), so the file holds the machine line
# and part of the tick long before the tick ends. What marks it done is the second memory sample,
# which the sampler's loop writes only after the first tick's ps and awk have exited and its
# 5-s sleep has passed. The loop's 600 tries of 0.5 s are a hang guard for a sampler that never
# completes a tick, which the first check below then names; no verdict rests on them.
dir=$(fixture sampler-runs)
# What a previous run left behind. The sampler truncates both files, so neither line survives
# into the reading.
printf 'stale\n' > "$dir/memory-samples.txt"
printf 'machine 999999999\n' > "$dir/cpu-samples.txt"
"$samples_script" sample "$dir" &
sampler=$!
ticked=no
for _ in $(seq 600); do
  # The numeric lines alone: the stale line is not one, and the sampler truncates the file before
  # it writes its first.
  if [ "$(grep -cE '^[0-9]+$' "$dir/memory-samples.txt" 2>/dev/null || true)" -ge 2 ]; then
    ticked=yes
    break
  fi
  sleep 0.5
done
kill "$sampler" 2>/dev/null || true
wait "$sampler" 2>/dev/null || true
check "it completed its first tick, which a second memory sample marks" "$(is "$ticked" yes)"
check "the memory samples are numbers of kB" \
  "$(is "$(grep -cEv '^[0-9]+$' "$dir/memory-samples.txt")" 0)"
check "the first CPU line of a tick is the machine's busy total" \
  "$(contains "$(head -n 1 "$dir/cpu-samples.txt")" '^machine [0-9][0-9]*$')"
# Over the first tick's lines alone, up to the second `machine` line: the kill above ends the
# sampler's shell and not the ps and awk of a tick it had started, so a later tick may still be
# half written when this reads.
check "every CPU line of the first tick is a pid, its ticks and its group" \
  "$(is "$(awk '/^machine / { n++ } n == 1' "$dir/cpu-samples.txt" |
    grep -cEv '^(machine [0-9]+|[0-9]+ [0-9]+ (browser|runner|dispatch|postgres|bun))$')" 0)"
check "the stale memory sample is gone" "$(is "$(grep -c stale "$dir/memory-samples.txt" || true)" 0)"
check "and the stale CPU sample with it" "$(is "$(grep -c 999999999 "$dir/cpu-samples.txt" || true)" 0)"
# The reading over what it just wrote: the numbers are the machine's, so what is asserted is
# that it reads at all and ends with the two lines a step prints.
run_report "$dir" "shard 1"
check "the reading over its own samples exits 0" "$(is "$status" 0)"
check "and prints the memory reading" \
  "$(contains "$out" '^::notice title=shard 1 MemAvailable::the lowest MemAvailable during the browser step was [0-9][0-9]* kB, over [0-9][0-9]* samples$')"
check "and the CPU reading, with its groups" \
  "$(contains "$out" '^::notice title=shard 1 CPU::the browser step used [0-9][0-9]* CPU-seconds over [0-9][0-9]* samples: browser .*everything else .*$')"

summary "dispatch-browser-samples.sh"
