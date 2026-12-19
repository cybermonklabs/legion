#!/usr/bin/env bash
# job.sh <step> [<step> ...]: the stop-stage controls of packages/dispatch's bounded-subprocess.ts,
# run in one build Job at the repository root of the commit under test, with this directory's
# files the same at every commit. Every result line starts with an upper-case tag.
#
#   calib    nine busy loops of #10742's shape, then K idle `sleep 3600` for K = 0, 300, 600, 1000,
#            1500 and 2000, and at each K one calib.ts reading
#   pfexit   pf-exiting.ts, alone and beside the nine busy loops
set -u
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(git -C "$here" rev-parse --show-toplevel)
pkg=$root/packages/dispatch

echo "== job at $(git -C "$root" rev-parse HEAD); kernel $(uname -r); nproc $(nproc); bun $(bun --revision)"
(cd "$here" && sha256sum -- *)
sha256sum "$pkg/e2e/__tests__/bounded-subprocess.ts"

entries() { find /proc -maxdepth 1 -name '[0-9]*' | wc -l; }
memory() { cat /sys/fs/cgroup/memory.current 2>/dev/null || echo unreadable; }
loops=()
start_loops() {
  for i in 1 2 3 4 5 6 7 8 9; do taskset -c 0-2 sh -c "while :; do :; done" & loops+=($!); done
  echo "LOOPS started: ${loops[*]}; affinity of the last: $(taskset -cp "${loops[-1]}")"
}
stop_loops() {
  kill "${loops[@]}" 2>/dev/null
  wait "${loops[@]}" 2>/dev/null
  loops=()
}

for step in "$@"; do
  echo "== step $step"
  case $step in
    calib)
      echo "CALIB pids.max=$(cat /sys/fs/cgroup/pids.max 2>&1) pid_max=$(cat /proc/sys/kernel/pid_max) entries=$(entries) memory=$(memory) memory.max=$(cat /sys/fs/cgroup/memory.max 2>&1)"
      start_loops
      idle=()
      for k in 0 300 600 1000 1500 2000; do
        while ((${#idle[@]} < k)); do
          sleep 3600 &
          idle+=($!)
        done
        sleep 3
        echo "CALIB k=$k entries=$(entries) memory=$(memory)"
        (cd "$pkg" && CALIB_LABEL="k=$k" bun "$here/calib.ts")
        echo "CALIB_RESULT k=$k exit $?"
      done
      kill "${idle[@]}" 2>/dev/null
      wait "${idle[@]}" 2>/dev/null
      stop_loops
      ;;
    pfexit)
      (cd "$pkg" && bun "$here/pf-exiting.ts") | sed 's/^PFEXIT/PFEXIT alone/'
      start_loops
      (cd "$pkg" && bun "$here/pf-exiting.ts") | sed 's/^PFEXIT/PFEXIT loops/'
      stop_loops
      ;;
    *)
      echo "unknown step $step"
      exit 2
      ;;
  esac
done
