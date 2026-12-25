#!/usr/bin/env bash
set -euo pipefail

usage='usage: planted-faults-test.sh <test pattern> <baseline binary> <fault binary>...'
pattern=${1:?$usage}
baseline=${2:?$usage}
shift 2
[ "$#" -gt 0 ] || { echo "planted-faults-test.sh: $usage" >&2; exit 2; }
export GO_TEST_WRAP=0
unset GO_TEST_RUN_FROM_BAZEL TESTBRIDGE_TEST_ONLY TEST_TOTAL_SHARDS TEST_SHARD_INDEX
if ! "$baseline" -test.run="$pattern" -test.count=1; then
  echo "planted-faults-test.sh: the baseline $baseline fails $pattern" >&2
  exit 1
fi
status=0
for fault in "$@"; do
  if "$fault" -test.run="$pattern" -test.count=1; then
    echo "planted-faults-test.sh: the fault binary $fault passes $pattern, so the test does not catch its fault" >&2
    status=1
  else
    echo "planted-faults-test.sh: $fault fails $pattern, as its fault should"
  fi
done
exit "$status"
