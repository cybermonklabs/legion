#!/usr/bin/env bash
# The control of found-rows-2-md lines 630 and 631 beside a busy disk, on a hosted ubuntu-24.04 runner.
# BASE and HEAD are full commits, ROUNDS the counted runs of each side, COUNTS the numbers of writers to
# try. BASE alone finds the lowest count at which TestNoLossControls gives up and line 631's test runs out
# of its time; HEAD does not run before. The test's sandbox lies on the runner's disk on both sides.
set -uo pipefail
O=$RUNNER_TEMP/control P=//packages/envoy/internal/dispatch/telemetry
R=telemetry_containers_no_loss_controls_test S=telemetry_containers_2_test
mkdir -p "$O"
say() { echo "CONTROL $*" | tee -a "$O/record.txt"; }
disk=$HOME/disk-sandbox L=$HOME/disk-load; export L
mkdir -p "$disk"
[ "$(git rev-parse HEAD)" = "$BASE" ] || { say "not at the base"; exit 2; }
git fetch -q --depth=1 origin "$HEAD" && git worktree add -q --detach "$RUNNER_TEMP/head" "$HEAD" || { say "no head"; exit 2; }
declare -A root=([base]=$PWD [head]=$RUNNER_TEMP/head)
flags=(--config=ci --nocache_test_results --flaky_test_attempts=1 --disk_cache="$HOME/bazel-disk" --test_output=summary --sandbox_base="$disk")
dev=$(df --output=source "$disk" | tail -1); name=$(basename "$(readlink -f "/sys/class/block/$(basename "$dev")/..")")
say "machine: $(grep -m1 '^model name' /proc/cpuinfo | sed 's/^[^:]*: *//'), $(nproc) CPUs, $(free -m | awk '/^Mem/{print $2}') MiB; the test on CPUs 0-2, the writers on CPU 3"
say "disk: $dev $(stat -f -c %T "$disk"), scheduler $(cat "/sys/block/$name/queue/scheduler" 2>/dev/null), $(df -BG --output=avail "$disk" | tail -1 | tr -d ' ') free, one synced write of 64 MiB: $(dd if=/dev/zero of="$HOME/one" bs=1M count=64 conv=fsync 2>&1 | tail -1 | sed 's/.*, //'); /dev/shm $(df -m --output=avail /dev/shm | tail -1 | tr -d ' ') MiB free"
for side in base head; do
  (cd "${root[$side]}" && bazel build "${flags[@]}" "$P:$R" "$P:$S" >"$O/build-$side.log" 2>&1) || { tail -40 "$O/build-$side.log"; say "the build of $side failed"; exit 2; }
  (cd "${root[$side]}" && bazel info --config=ci bazel-testlogs 2>/dev/null) >"$RUNNER_TEMP/logs-$side" || exit 2
  (cd "${root[$side]}" && bazel shutdown)
  say "built $side at $(git -C "${root[$side]}" rev-parse HEAD), $(date -u +%T)"
done
beside=()
start() {
  local i
  mkdir -p "$L"
  for ((i = 0; i < $1; i++)); do setsid taskset -c 3 bash -c 'while :; do dd if=/dev/zero of="$L/$0" bs=1M count=32 conv=notrunc status=none; done' "$i" & beside+=($!); done
  sleep 60
}
stop() {
  local p
  for p in "${beside[@]}"; do kill -KILL -- "-$p" 2>/dev/null; done
  [ ${#beside[@]} = 0 ] || wait "${beside[@]}" 2>/dev/null
  beside=(); rm -rf "$L"; sync
}
trap stop EXIT
waited() { awk '/^some/{sub("total=", "", $NF); print $NF}' "/proc/pressure/$1"; }
run() { # NAME SIDE TARGET WRITERS; sets got
  local id=$1 side=$2 t=$3 rc=0 i0 i1 c0 c1 t0 t1 log=$O/$1.test.log
  start "$4"
  i0=$(waited io) c0=$(waited cpu) t0=$(date +%s%6N)
  (cd "${root[$side]}" && taskset -c 0-2 bazel test "${flags[@]}" --local_test_jobs=1 "$P:$t") >"$O/$id.bazel.log" 2>&1 || rc=$?
  i1=$(waited io) c1=$(waited cpu) t1=$(date +%s%6N)
  (cd "${root[$side]}" && bazel shutdown) >/dev/null 2>&1
  stop
  tr -d '\026' <"$(cat "$RUNNER_TEMP/logs-$side")/${P#//}/$t/test.log" >"$log"
  if [ "$rc" = 0 ]; then got=passed
  elif grep -qE 'panic: test timed out|gave up waiting for' "$log" || grep -q TIMEOUT "$O/$id.bazel.log"; then got=out-of-time
  else got=other; fi
  say "RUN $id $side $t $got writers=$4 took=$(((t1 - t0) / 1000000))s disk_waited=$(((i1 - i0) * 100 / (t1 - t0)))% cpu_waited=$(((c1 - c0) * 100 / (t1 - t0)))% servers=$(grep -oE 'using (tmpfs|disk)|No logs exists in [^ ]*disk-sandbox' "$log" | sed 's/No logs.*/on the disk/' | sort | uniq -c | tr -s ' \n' ' ') cases=$(grep -oE '^--- (PASS|FAIL): [^/ ]+ \([0-9.]+s\)' "$log" | tr '\n' ';') running=$(grep -oE '^	+Test[A-Za-z]+ \([0-9ms]+\)' "$log" | tr -s '\t\n' ' ') said=$(grep -ohE 'gave up waiting for .*' "$log" | head -n 1 | cut -c1-110 | tr ' ' _) exit=$rc"
}
found=
for n in $COUNTS; do
  run "search-$n-two" base "$R" "$n"
  [ "$got" = out-of-time ] || continue
  run "search-$n-one" base "$S" "$n"
  [ "$got" = out-of-time ] && { found=$n; break; }
done
[ -n "$found" ] || { say "END no count of $COUNTS breaks both targets at the base"; exit 1; }
say "the load: $found writers, found on the base alone"
declare -A held=()
for ((k = 1; k <= ROUNDS; k++)); do
  for t in "$R" "$S"; do
    for side in base head; do
      run "count-$k-$side-$t" "$side" "$t" "$found"
      held[$side-$t-$got]=$((${held[$side-$t-$got]:-0} + 1))
    done
  done
done
ok=yes
for t in "$R" "$S"; do
  say "COUNT $t: the base ran out of its time ${held[base-$t-out-of-time]:-0} of $ROUNDS, the head passed ${held[head-$t-passed]:-0} of $ROUNDS"
  [ "${held[base-$t-out-of-time]:-0}${held[head-$t-passed]:-0}" = "$ROUNDS$ROUNDS" ] || ok=no
done
say "END holds: $ok"
