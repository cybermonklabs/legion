#!/usr/bin/env bash
set -euo pipefail

directory=${1:?usage: python-unittest.sh <directory> <module>...}
shift
[ "$#" -gt 0 ] || { echo "python-unittest.sh: no test module to run" >&2; exit 2; }
shards=${TEST_TOTAL_SHARDS:-1}
shard=${TEST_SHARD_INDEX:-0}
[ -z "${TEST_SHARD_STATUS_FILE:-}" ] || touch "$TEST_SHARD_STATUS_FILE"
modules=()
for ((i = shard; i < $#; i += shards)); do
  modules+=("${@:i+1:1}")
done
[ "${#modules[@]}" -gt 0 ] || { echo "python-unittest.sh: shard $shard of $shards has no modules" >&2; exit 2; }
root=$TEST_TMPDIR/root
mkdir -p "$root"
cp -RL "$TEST_SRCDIR/_main/." "$root/"
cd "$root/$directory"
exec python3 -B -m unittest -v "${modules[@]}"
