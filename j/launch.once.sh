#!/usr/bin/env bash
# usage: launch.nolock.sh <name>:<commit>:<release>:<target,target>...   one launch at a time; a launch ends when its Job exists; waits with builtins alone
D=/legion/scratch/tmp/fd-tester7; cd $D; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
p=//packages/envoy/cmd/dispatch:zz_tester_
[ -p w/tick5 ] || mkfifo w/tick5; exec 9<>w/tick5
free() { local k v; while read -r k v _; do [ "$k" = MemAvailable: ] && { REPLY_KB=$v; return; }; done < /proc/meminfo; REPLY_KB=0; }
has() { local l; [ -f "$D/$1.out" ] || return 1; while IFS= read -r l; do [[ $l == *"$2"* ]] && return 0; done < "$D/$1.out"; return 1; }
for spec in "$@"; do
  IFS=: read -r n c r targets <<< "$spec"; labels=(); IFS=, read -ra names <<< "$targets"; for t in "${names[@]}"; do labels+=("${p}${t}_test"); done
  has "$n" ': job builds/' && { echo "$n has its Job already"; continue; }
  for try in 1 2 3; do
    while free; [ "${REPLY_KB:-0}" -lt 2097152 ]; do read -r -t 60 -u 9; done
    printf '%(%H:%M:%SZ)T %s: launch %s\n' -1 "$n" "$try"
    bash t/run1.sh "$c" "$n" "$r" "${labels[@]}" > "$n.sum" & pid=$!
    while kill -0 $pid 2>/dev/null && ! has "$n" ': job builds/'; do read -r -t 5 -u 9; done
    has "$n" ': job builds/' && { printf '%(%H:%M:%SZ)T %s has its Job\n' -1 "$n"; break; }
    wait $pid; echo "try $try of $n made no Job"; read -r -t 30 -u 9
  done
done
wait
for spec in "$@"; do n=${spec%%:*}; echo "$n: $(tail -1 "$n.out" | cut -c1-200)"; done
