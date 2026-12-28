#!/usr/bin/env bash
# The control of found-rows-2-md line 446, on a hosted ubuntu-24.04 runner: ClickHouse test servers that
# start together beside eight readers of the disk while their program file is not in memory.
# BASE and HEAD are full commits, TARGETS exact Bazel labels that run at the same time, ROUNDS the runs of
# each side. Before each run the program file alone is put out of memory; nothing else differs from `ci`.
set -uo pipefail
O=$RUNNER_TEMP/control big=$HOME/readers
read -ra targets <<<"$TARGETS"
mkdir -p "$O" "$big"
say() { echo "CONTROL $*" | tee -a "$O/record.txt"; }
[ "$(git rev-parse HEAD)" = "$BASE" ] || { say "not at the base"; exit 2; }
git fetch -q --depth=1 origin "$HEAD" && git worktree add -q --detach "$RUNNER_TEMP/head" "$HEAD" || { say "no head"; exit 2; }
declare -A root=([base]=$PWD [head]=$RUNNER_TEMP/head) program=() logs=()
flags=(--config=ci --nocache_test_results --flaky_test_attempts=1 --disk_cache="$HOME/bazel-disk" --test_output=summary --keep_going --local_test_jobs="${#targets[@]}")
say "machine: $(grep -m1 '^model name' /proc/cpuinfo | sed 's/^[^:]*: *//'), $(nproc) CPUs, $(free -m | awk '/^Mem/{print $2}') MiB"
for side in base head; do
  (cd "${root[$side]}" && bazel build "${flags[@]}" "${targets[@]}" //bazel/clickhouse:clickhouse >"$O/build-$side.log" 2>&1) || { tail -40 "$O/build-$side.log"; say "the build of $side failed"; exit 2; }
  logs[$side]=$(cd "${root[$side]}" && bazel info --config=ci bazel-testlogs 2>/dev/null)
  file=$(cd "${root[$side]}" && bazel cquery --config=ci --output=files //bazel/clickhouse:clickhouse 2>/dev/null | tail -1)
  for at in execution_root output_base; do
    program[$side]=$(readlink -f "$(cd "${root[$side]}" && bazel info --config=ci "$at" 2>/dev/null)/$file")
    [ ! -x "${program[$side]}" ] || break
  done
  [ -x "${program[$side]}" ] || { say "no ClickHouse program at $side"; exit 2; }
  say "built $side at $(git -C "${root[$side]}" rev-parse HEAD), $(date -u +%T); its program is $(stat -c %s "${program[$side]}") bytes"
done
for i in 0 1 2 3; do head -c 2G /dev/urandom >"$big/$i"; done
sync
beside=()
start() {
  local i
  for ((i = 0; i < 8; i++)); do setsid bash -c 'while :; do dd if="$0" of=/dev/null bs=1M iflag=direct skip=$((RANDOM % 1500)) count=400 status=none; done' "$big/$((i % 4))" & beside+=($!); done
  sleep 15
}
stop() {
  local p
  for p in "${beside[@]}"; do kill -KILL -- "-$p" 2>/dev/null; done
  [ ${#beside[@]} = 0 ] || wait "${beside[@]}" 2>/dev/null
  beside=()
}
trap stop EXIT
in_memory() { echo $(($(fincore -b -n -o RES "$1") / 1048576)); }
cold() { # SIDE: puts the side's program out of memory
  python3 -c 'import os,sys; os.posix_fadvise(os.open(sys.argv[1], os.O_RDONLY), 0, 0, os.POSIX_FADV_DONTNEED)' "${program[$1]}"
  in_memory "${program[$1]}"
}
silence() { # LOG: the seconds before the server's first Keeper line in which it wrote nothing
  python3 - "$1" <<'PY'
import datetime, re, sys
last = None
for line in open(sys.argv[1], errors="replace"):
    m = re.search(r"(\d{4}\.\d\d\.\d\d \d\d:\d\d:\d\d\.\d{6}) \[ \d+ \]", line)
    if not m:
        continue
    at = datetime.datetime.strptime(m[1], "%Y.%m.%d %H:%M:%S.%f")
    if "KeeperLogStore: No logs exists" in line:
        print(f"{(at - last).total_seconds():.1f}s" if last else "?")
        break
    last = at
else:
    print("no Keeper line")
PY
}
declare -A held=()
run() { # NAME SIDE
  local id=$1 side=$2 label t name line got left t0
  start
  left=$(cold "$side") t0=$(date +%s)
  (cd "${root[$side]}" && bazel test "${flags[@]}" "${targets[@]}") >"$O/$id.bazel.log" 2>&1
  t0=$(($(date +%s) - t0))
  stop
  say "RUN $id $side took=${t0}s program_in_memory_before=${left}MiB after=$(in_memory "${program[$side]}")MiB"
  for label in "${targets[@]}"; do
    name=${label##*:} t=${label#//} line=$(grep -aE "^$label +" "$O/$id.bazel.log" | tail -1 | sed -E 's/\x1b\[[0-9;]*m//g; s/^[^ ]+ +//' | tr -s ' ')
    t=${t/://}
    tr -d '\016\017\026' <"${logs[$side]}/$t/test.log" >"$O/$id.$name.test.log" 2>/dev/null
    case $line in *TIMEOUT*) got=out-of-time ;; *PASSED*) got=passed ;; *) got=other ;; esac
    [ "$got" != other ] || ! grep -qE 'panic: test timed out|took [0-9.]+ s; cap [0-9]+ s' "$O/$id.$name.test.log" || got=out-of-time
    held[$side-$label-$got]=$((${held[$side-$label-$got]:-0} + 1))
    say "  $name: $got ($line); silent before Keeper: $(silence "$O/$id.$name.test.log")"
  done
}
for ((k = 1; k <= ROUNDS; k++)); do
  for side in base head; do run "$k-$side" "$side"; done
done
ok=yes
for label in "${targets[@]}"; do
  say "COUNT $label: the base ran out of its time ${held[base-$label-out-of-time]:-0} of $ROUNDS, the head passed ${held[head-$label-passed]:-0} of $ROUNDS"
  [ "${held[base-$label-out-of-time]:-0}-${held[head-$label-passed]:-0}" = "$ROUNDS-$ROUNDS" ] || ok=no
done
keeper() { # SIDE: how long the replicas' Keeper takes to its first answer
  local side=$1 dir t0 answer= left pid
  dir=$(mktemp -d /dev/shm/keeper.XXXXXX)
  start
  left=$(cold "$side") t0=$(date +%s%N)
  env RUNFILES_DIR=/ TEST_TMPDIR="$dir" CLICKHOUSE="${program[$side]#/}" CLICKHOUSE_KEEPER_PORT=19181 CLICKHOUSE_RAFT_PORT=19234 \
    KEEPER_CONFIG="${root[$side]#/}/packages/envoy/internal/dispatch/telemetry/telemetrytest/clickhouse/keeper.xml" \
    setsid bash "${root[$side]}/bazel/clickhouse/run-keeper.sh" >"$O/keeper-$side.log" 2>&1 &
  pid=$!
  until [ "$answer" = imok ] || [ $((($(date +%s%N) - t0) / 1000000000)) -gt 180 ]; do
    answer=$( { exec 3<>/dev/tcp/127.0.0.1/19181 && printf ruok >&3 && timeout 5 head -c 4 <&3; } 2>/dev/null)
    sleep 0.05
  done
  say "KEEPER $side: ${answer:-no answer} after $((($(date +%s%N) - t0) / 1000000)) ms; program_in_memory_before=${left}MiB"
  kill -KILL -- "-$pid" 2>/dev/null; wait "$pid" 2>/dev/null
  stop; rm -rf "$dir"
}
for k in 1 2; do for side in base head; do keeper "$side"; done; done
say "END holds: $ok"
