#!/usr/bin/env bash
# usage: launch.sh <name>:<commit>:<release>:<target,target>...   launches each run by the lock of INFRA-10507, one at a time; waits with builtins alone
D=/legion/scratch/tmp/fd-tester7; cd $D; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; L=/legion/scratch/tmp/launching-10507; mine=
p=//packages/envoy/cmd/dispatch:zz_tester_
[ -p w/tick ] || mkfifo w/tick; exec 9<>w/tick
trap '[ -n "$mine" ] && rmdir $L 2>/dev/null' EXIT
free() { local k v; while read -r k v _; do [ "$k" = MemAvailable: ] && { REPLY_KB=$v; return; }; done < /proc/meminfo; REPLY_KB=0; }
has() { local l; [ -f "$D/$1.out" ] || return 1; while IFS= read -r l; do [[ $l == *"$2"* ]] && return 0; done < "$D/$1.out"; return 1; }
lock() { until mkdir $L 2>/dev/null; do find $L -maxdepth 0 -mmin +6 -exec rmdir {} \; 2>/dev/null; read -r -t 3 -u 9; done; mine=1; }
unlock() { rmdir $L 2>/dev/null; mine=; }
for spec in "$@"; do
  IFS=: read -r n c r targets <<< "$spec"; labels=(); IFS=, read -ra names <<< "$targets"; for t in "${names[@]}"; do labels+=("${p}${t}_test"); done
  has "$n" 'placed the Job' && { echo "$n is placed already"; continue; }
  for try in 1 2 3 4; do
    while free; [ "${REPLY_KB:-0}" -lt 1800000 ]; do read -r -t 15 -u 9; done
    lock; printf '%(%H:%M:%SZ)T %s: the lock is mine\n' -1 "$n"
    bash t/run.sh "$c" "$n" "$r" "${labels[@]}" > "$n.sum" & pid=$!
    while kill -0 $pid 2>/dev/null && ! has "$n" 'placed the Job'; do read -r -t 5 -u 9; done
    unlock
    has "$n" 'placed the Job' && { printf '%(%H:%M:%SZ)T %s placed\n' -1 "$n"; break; }
    wait $pid; echo "try $try of $n did not reach the cluster"; read -r -t 30 -u 9
  done
done
wait
for spec in "$@"; do n=${spec%%:*}; echo "$n: $(tail -1 "$n.out" | cut -c1-200)"; done
