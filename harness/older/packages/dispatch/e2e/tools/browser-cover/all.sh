#!/usr/bin/env bash
set -uo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
sha=${1:?usage: all.sh <sha> <real shards> <out dir>} shards=${2:?} out=${3:?}
[[ $shards =~ ^[1-9][0-9]*$ && $((shards)) == "$shards" ]] \
  || { echo "all.sh: real shard count must be a positive integer" >&2; exit 2; }
mkdir -p "$out"
pids=()
labels=()
for ((shard=0; shard<shards; )); do
  ((++shard))
  RESULT_DIR=$out "$here/run.sh" "$sha" real "$shard" "$shards" "${BS_DEADLINE:-5400}" > "$out/real-$shard.out" 2>&1 &
  pids+=("$!") labels+=("real-$shard")
  sleep 2
done
RESULT_DIR=$out "$here/run.sh" "$sha" stub 1 1 "${BS_DEADLINE:-5400}" > "$out/stub-1.out" 2>&1 &
pids+=("$!") labels+=("stub-1")
status=0
for i in "${!pids[@]}"; do
  shard_status=0
  wait "${pids[$i]}" || shard_status=$?
  echo "${labels[$i]} exit $shard_status"
  if [ "$status" -eq 0 ]; then status=$shard_status; fi
done
exit "$status"
