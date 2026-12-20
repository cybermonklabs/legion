#!/usr/bin/env bash
# all.sh <sha> <real shards> <out dir>: run the whole full lane with coverage: <real shards> real
# Jobs and one stub Job at once (run.sh each), each result decoded into <out dir>, each run's own
# output in <out dir>/<stack>-<shard>.out. Prints one line per Job's exit status. Each run.sh reads
# its required inputs from this environment.
set -uo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
sha=${1:?usage: all.sh <sha> <real shards> <out dir>} shards=${2:?} out=${3:?}
mkdir -p "$out"
pids=()
labels=()
for shard in $(seq 1 "$shards"); do
  RESULT_DIR=$out "$here/run.sh" "$sha" real "$shard" "$shards" "${BS_DEADLINE:-5400}" > "$out/real-$shard.out" 2>&1 &
  pids+=("$!") labels+=("real-$shard")
  sleep 2
done
RESULT_DIR=$out "$here/run.sh" "$sha" stub 1 1 "${BS_DEADLINE:-5400}" > "$out/stub-1.out" 2>&1 &
pids+=("$!") labels+=("stub-1")
for i in "${!pids[@]}"; do
  wait "${pids[$i]}"
  echo "${labels[$i]} exit $?"
done
