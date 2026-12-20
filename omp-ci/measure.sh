#!/usr/bin/env bash
# Records a job's wall time, peak memory and free disk, as GitHub names the job.
#
#   measure.sh start           note the time and the free disk, and sample memory every 5 s in the background
#   measure.sh mark <label>    note the free disk now, under <label>
#   measure.sh stop <file>     stop sampling; write the record to <file>, the samples beside it as <file>.samples.tsv,
#                              and the record to the step summary
#
# The state lives in $RUNNER_TEMP/omp-measure. The job's check-run name comes from $OMP_CHECK_RUN, because a job's
# `name` is not in its environment. Used memory is total minus available on Linux, and active plus wired plus
# compressed pages on macOS; swap is counted apart.
set -euo pipefail

state="${RUNNER_TEMP:?}/omp-measure"
workspace="${GITHUB_WORKSPACE:-$PWD}"

die() {
  echo "measure.sh: $*" >&2
  exit 1
}

# Free kilobytes on the filesystem that holds the workspace.
free_kb() {
  df -Pk "$workspace" | awk 'NR == 2 { print $4 }'
}

gib() {
  awk -v b="$1" 'BEGIN { printf "%.1f GiB", b / 1073741824 }'
}

# One sample: the epoch, used memory and used swap in bytes.
sample() {
  case "$(uname -s)" in
    Linux)
      awk -v now="$(date +%s)" '
        /^MemTotal:/ { total = $2 } /^MemAvailable:/ { avail = $2 }
        /^SwapTotal:/ { swap = $2 } /^SwapFree:/ { swapfree = $2 }
        END { printf "%d\t%d\t%d\n", now, (total - avail) * 1024, (swap - swapfree) * 1024 }' /proc/meminfo
      ;;
    Darwin)
      local swap
      swap=$(sysctl -n vm.swapusage | awk '{ for (i = 1; i < NF; i++) if ($i == "used") { v = $(i + 2); sub(/M$/, "", v); print v * 1048576 } }')
      vm_stat | awk -v now="$(date +%s)" -v swap="${swap:-0}" '
        /page size of/ { for (i = 1; i <= NF; i++) if ($i == "of") page = $(i + 1) }
        /^Pages active:/ || /^Pages wired down:/ || /^Pages occupied by compressor:/ { gsub(/\./, "", $NF); pages += $NF }
        END { printf "%d\t%d\t%d\n", now, pages * page, swap }'
      ;;
  esac
}

memory_total() {
  case "$(uname -s)" in
    Linux) awk '/^MemTotal:/ { print $2 * 1024 }' /proc/meminfo ;;
    Darwin) sysctl -n hw.memsize ;;
  esac
}

case "${1:-}" in
  start)
    mkdir -p "$state"
    date +%s >"$state/start"
    printf 'free disk at start\t%s\n' "$(free_kb)" >"$state/disk"
    : >"$state/samples.tsv"
    nohup "$0" sample-loop >/dev/null 2>&1 &
    echo $! >"$state/sampler.pid"
    ;;
  sample-loop)
    while :; do
      sample >>"$state/samples.tsv"
      sleep 5
    done
    ;;
  mark)
    [ $# -eq 2 ] || die "usage: measure.sh mark <label>"
    printf 'free disk %s\t%s\n' "$2" "$(free_kb)" >>"$state/disk"
    ;;
  stop)
    [ $# -eq 2 ] || die "usage: measure.sh stop <file>"
    out=$2
    [ -f "$state/start" ] || die "measure.sh start did not run in this job"
    kill "$(cat "$state/sampler.pid")" 2>/dev/null || true
    sample >>"$state/samples.tsv"
    printf 'free disk at end\t%s\n' "$(free_kb)" >>"$state/disk"
    start=$(cat "$state/start")
    wall=$(($(date +%s) - start))
    peak=$(awk -F'\t' '$2 > m { m = $2 } END { print m + 0 }' "$state/samples.tsv")
    peak_swap=$(awk -F'\t' '$3 > m { m = $3 } END { print m + 0 }' "$state/samples.tsv")
    mkdir -p "$(dirname "$out")"
    {
      echo "workflow: ${GITHUB_WORKFLOW:-}, job: ${GITHUB_JOB:-}, check run: ${OMP_CHECK_RUN:-}"
      echo "run: ${GITHUB_REPOSITORY:-} run ${GITHUB_RUN_ID:-} attempt ${GITHUB_RUN_ATTEMPT:-}, branch commit ${GITHUB_SHA:-}, Bun commit ${OMP_TREE_SHA:-}"
      echo "runner: ${OMP_RUNNER:-} (${ImageOS:-} ${ImageVersion:-}, ${RUNNER_OS:-} ${RUNNER_ARCH:-}), $(getconf _NPROCESSORS_ONLN) CPUs, $(gib "$(memory_total)") memory"
      echo "wall time: $((wall / 3600))h$((wall % 3600 / 60))m$((wall % 60))s ($wall s, from measure.sh start)"
      echo "peak memory used: $(gib "$peak"), peak swap used: $(gib "$peak_swap") ($(wc -l <"$state/samples.tsv" | tr -d ' ') samples, 5 s apart)"
      while IFS=$'\t' read -r label kb; do
        echo "$label: $(gib $((kb * 1024)))"
      done <"$state/disk"
    } >"$out"
    cp "$state/samples.tsv" "$out.samples.tsv"
    cat "$out"
    if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
      { echo '```'; cat "$out"; echo '```'; } >>"$GITHUB_STEP_SUMMARY"
    fi
    ;;
  *) die "usage: measure.sh start | mark <label> | stop <file>" ;;
esac
