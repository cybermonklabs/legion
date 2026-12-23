#!/usr/bin/env bash
# Memory and CPU sampling for dispatch-browser-shard-suite.sh.
#
# Two modes, the two halves of one reading:
#
#   packages/dispatch/e2e/tools/dispatch-browser-samples.sh sample <dir> &
#   packages/dispatch/e2e/tools/dispatch-browser-samples.sh report <dir> "<title>"
#
# `sample` truncates <dir>/memory-samples.txt and <dir>/cpu-samples.txt and runs in the
# foreground until the caller stops it.
#
# `report` prints two notices under the title the caller supplies. Bazel keeps the sample files
# beside the shard's other test outputs.
#
# What the tick records, every 5 s for the length of the browser step:
#
# MemAvailable, from /proc/meminfo. The stacks' Postgres containers run outside the job's cgroup,
# so /proc/meminfo is the one reading that counts them, and the lowest value over the step is
# what the reading prints.
#
# Beside it, where the CPU goes, which is the bound a run of four workers on four vCPU hits: one
# line per process of a named group, with the CPU that process has used, read
# from /proc/<pid>/stat. `pidstat` is not on the runner image and `ps -o pcpu` is a process's
# average over its whole life, not what it spent since the last tick, so neither answers this;
# /proc costs one `ps` and one `awk` per tick. A group's total is the sum of its processes'
# ticks apart, and the whole reading of a process this tick first saw, which is what catches a
# renderer that was started after the last tick. Nothing is ever counted twice, so the named
# groups are a floor: what is lost is a process that lived and died inside one tick, and the
# last seconds of one that died between ticks. `everything else` is the machine's own busy time
# (/proc/stat) less the named groups, so a reader sees the whole step without downloading the
# samples: it holds that loss, the runner's own work, any container on the machine (the shard
# job's file store) and the sampler itself. On the alone job it is also the reading that says
# the machine was quiet, which is the claim those rows rest on.
#
# Run from anywhere: it reads /proc and writes only inside <dir>.
set -euo pipefail
shopt -s inherit_errexit

usage() {
  echo "::error::dispatch-browser-samples.sh takes a mode and its arguments:" \
    "packages/dispatch/e2e/tools/dispatch-browser-samples.sh sample <dir>, which samples until it is" \
    "killed, or packages/dispatch/e2e/tools/dispatch-browser-samples.sh report <dir> <title>, which prints" \
    "the two readings. It was given: $*"
  exit 1
}

[ "$#" -ge 2 ] || usage "$@"
mode=$1
dir=$2
memory="$dir/memory-samples.txt"
cpu="$dir/cpu-samples.txt"

case "$mode" in
  sample)
    [ "$#" -eq 2 ] || usage "$@"
    [ -d "$dir" ] || { echo "::error::dispatch-browser-samples.sh sample: $dir is not a directory"; exit 1; }
    # Truncated, not appended to: a step that sampled before (a re-run of the script in one job)
    # would otherwise have its readings taken over two runs of the suite.
    : > "$memory"
    : > "$cpu"
    while :; do
      awk '/^MemAvailable:/ { print $2 }' /proc/meminfo >> "$memory"
      # One tick of the CPU reading: the machine's own busy total first, then one line per
      # process of a named group, `<pid> <ticks> <group>`. The machine line is written by the
      # BEGIN block, so it is always this tick's first line, and the reading below counts a tick
      # by it.
      #
      # `dispatch` is the Dispatch server, told by the program it runs, `$2`, the first word of
      # its arguments: run-server.sh execs it as the path DISPATCH_E2E_SERVER_BIN names, which in
      # both browser jobs is the server of //packages/envoy:dispatch_e2e_binaries under the
      # target's runfiles, `.../dispatch_e2e_binaries/dispatch`, and as `./dispatch-e2e` where it
      # builds its own. The broker's commands sit in the same directory
      # (`.../dispatch_e2e_binaries/broker`) and are not the server, which is why the program's
      # own name is read rather than its directory.
      ps -eo pid=,args= | awk '
        function group(args, program) {
          if (args ~ /ms-playwright/)     return "browser"
          if (args ~ /(^|\/)bun( |$)/)    return "bun"
          if (args ~ /playwright/)        return "runner"
          if (program ~ /(^|\/)dispatch(-e2e)?$/) return "dispatch"
          if (args ~ /postgres|psql/)     return "postgres"
          return ""
        }
        BEGIN { while ((getline l < "/proc/stat") > 0) if (l ~ /^cpu /) { split(l, c); print "machine", c[2]+c[3]+c[4]+c[7]+c[8]+c[9]; break } }
        { g = group($0, $2); if (g == "") next
          if ((getline l < ("/proc/" $1 "/stat")) <= 0) next
          close("/proc/" $1 "/stat"); sub(/^[^ ]+ \(.*\) /, "", l); split(l, s)
          print $1, s[12] + s[13], g }' >> "$cpu"
      sleep 5
    done
    ;;
  report)
    [ "$#" -eq 3 ] || usage "$@"
    title=$3
    # Escape notice titles so GitHub does not read a comma in the title as a property separator.
    # Escape percent first so existing percent-encoded text survives the runner's one decode.
    title=${title//%/%25}
    title=${title//,/%2C}
    title=${title//:/%3A}
    # A sampler that never started wrote no file. /dev/null gives the readings below zero
    # samples, so each says it took none rather than ending the step that called it: the step's
    # own exit is the suite's status, and a missing reading must not take that over.
    [ -f "$memory" ] || memory=/dev/null
    [ -f "$cpu" ] || cpu=/dev/null
    # The lowest MemAvailable of the step, over the samples that are numbers: a short write at
    # the moment the sampler was killed is not a reading of anything.
    awk -v title="$title" '$1 ~ /^[0-9]+$/ { if (++n == 1 || $1 + 0 < low) low = $1 + 0 } END { if (n) printf "::notice title=%s MemAvailable::the lowest MemAvailable during the browser step was %d kB, over %d samples\n", title, low, n; else print "::warning::the browser step took no MemAvailable sample" }' "$memory"
    # Where the CPU went, in the groups the tick names. A tick is a `machine` line and the
    # process lines after it; the busy time between two ticks is the difference of their machine
    # totals, and a group's is the sum over its processes of the same difference. A process the
    # first tick already saw contributes nothing for the time before it, which is why the first
    # tick sets a baseline and adds nothing; a process a later tick first sees contributes its
    # whole reading, since it was started inside the step. A `<` difference is a pid reused by
    # another process, which contributes nothing rather than a negative.
    awk -v title="$title" '
      $1 == "machine" { if (samples++) busy += $2 - was; was = $2; next }
      ($1, $3) in seen { if ($2 >= seen[$1, $3]) group[$3] += $2 - seen[$1, $3]; seen[$1, $3] = $2; next }
      { if (samples > 1) group[$3] += $2; seen[$1, $3] = $2 }
      END {
        if (!samples) { print "::warning::the browser step took no CPU sample"; exit }
        split("browser runner dispatch postgres bun", names, " ")
        for (i = 1; i <= 5; i++) {
          named += group[names[i]]
          split_up = split_up sprintf("%s %.0f (%.0f%%), ", names[i], group[names[i]] / 100, busy ? 100 * group[names[i]] / busy : 0)
        }
        printf "::notice title=%s CPU::the browser step used %.0f CPU-seconds over %d samples: %severything else %.0f (%.0f%%)\n", title, busy / 100, samples, split_up, (busy - named) / 100, busy ? 100 * (busy - named) / busy : 0
      }' "$cpu"
    ;;
  *)
    usage "$@"
    ;;
esac
