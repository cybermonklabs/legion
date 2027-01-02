#!/usr/bin/env bash
# usage: seen.sh <commit> : waits until the Job has answered the commit, then prints the answer
log=${LOG:-/legion/scratch/tmp/er-tools/out-serve4/log}
for _ in $(seq 400); do grep -q "#### end .* $1" "$log" 2>/dev/null && break; sleep 5; done
awk -v c="$1" '$1=="####" && $2!="end" && $3==c {on=1} on {print} $1=="####" && $2=="end" && $4==c {on=0}' "$log"
