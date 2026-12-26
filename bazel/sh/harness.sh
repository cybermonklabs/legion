#!/bin/sh
# shellcheck shell=bash
legion_runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-$0.runfiles}}
if [ -n "${TEST_SRCDIR:-}${RUNFILES_DIR:-}${TEST_TARGET:-}${RUNFILES_MANIFEST_FILE:-}" ] || [ -d "$legion_runfiles" ]; then
  # shellcheck source=/dev/null
  . "$legion_runfiles/_main/bazel/sh/runtime.sh" || exit
  legion_bash_bootstrap "$@"
elif [ -z "${BASH_VERSION:-}" ] || [ "${BASH##*/}" = sh ]; then
  exec bash "$0" "$@"
fi
set -euo pipefail

usage='usage: harness.sh [--parts <list flag> [--deadline <NAME>]] <harness from the root> [<argument>...]'
list_flag=''
deadline_name=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --parts) list_flag=${2:?$usage}; shift 2 ;;
    --deadline) deadline_name=${2:?$usage}; shift 2 ;;
    *) break ;;
  esac
done
harness=${1:?$usage}
shift
[ -z "$deadline_name" ] || [ -n "$list_flag" ] || { echo "harness.sh: --deadline is a part's, so it takes --parts" >&2; exit 2; }

if [ -n "$deadline_name" ]; then
  start_ms=$(($(date +%s%N) / 1000000))
  export "$deadline_name=$((start_ms + (${TEST_TIMEOUT:?Bazel sets TEST_TIMEOUT} - 30) * 1000))"
fi

root=$TEST_SRCDIR/_main
mkdir -p "$TEST_TMPDIR/home"
if [ "${LEGION_HARNESS_READONLY_RUNFILES:-}" != yes ]; then
  root=$TEST_TMPDIR/root
  mkdir -p "$root"
  cp -RL "$TEST_SRCDIR/_main/." "$root/"
fi
export HOME=$TEST_TMPDIR/home
cd "$root"

if [ -z "$list_flag" ]; then
  exec "./$harness" "$@"
fi

[ "$#" -eq 0 ] || { echo "harness.sh: a harness run in parts takes no argument but its part" >&2; exit 2; }
listing=$("./$harness" "$list_flag") || {
  echo "harness.sh: $harness $list_flag failed, so its parts are unknown" >&2
  exit 1
}
mapfile -t parts <<<"$listing"
if [ -z "${parts[0]:-}" ]; then
  echo "harness.sh: $harness $list_flag listed no part" >&2
  exit 1
fi

shards=${TEST_TOTAL_SHARDS:-1}
shard=${TEST_SHARD_INDEX:-0}
[ -z "${TEST_SHARD_STATUS_FILE:-}" ] || touch "$TEST_SHARD_STATUS_FILE"

ran=() failed=()
for index in "${!parts[@]}"; do
  ((index % shards == shard)) || continue
  part=${parts[$index]}
  ran+=("$part")
  echo "harness.sh: part $part"
  if ! "./$harness" "$part"; then
    failed+=("$part")
    echo "harness.sh: part $part failed"
  fi
done

echo "harness.sh: shard $((shard + 1)) of $shards ran ${#ran[@]} of ${#parts[@]} parts: ${ran[*]:-none}"
if [ "${#failed[@]}" -gt 0 ]; then
  echo "harness.sh: ${#failed[@]} failed: ${failed[*]}" >&2
  exit 1
fi
