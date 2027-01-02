#!/usr/bin/env bash
# usage: again.sh <log name> <command>...; repeats the run while the manager refused its Job, three times at most.
n=$1; shift; D=/legion/scratch/tmp/fd
for try in 1 2 3 4 5 6; do
  "$@"
  grep -aqE 'refused the Job|cannot fetch commit' "$D/$n.out" || break
  echo "try $try of $n: the manager refused the Job"; sleep 45
done
