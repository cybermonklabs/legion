#!/usr/bin/env bash
set -u
name=$1 ref=$2 test=$3 count=$4
log="/legion/scratch/tmp/i8524/job-$name.log"
args=(); for n in 1 2 3 4 5 6 7 8; do args+=(--bazel "//packages/daemon/internal/daemon:daemon_test_shard_$n"); done
"$LEGION_REMOTE_TEST" --ref "$ref" "${args[@]}" --test-arg "-test.run=^$test\$" --test-arg "-test.count=$count" > "$log" 2>&1
echo "$name exit $?"
full=$(grep -oE 'full log: [^ ]+' "$log" | cut -d' ' -f3)
echo "runs that failed: $(grep -caE -- "--- FAIL: $test " "${full:-$log}"), that passed in a red target: $(grep -caE -- "--- PASS: $test " "${full:-$log}")"
grep -E '^//.* (PASSED|FAILED|TIMEOUT)' "$log" | cut -c1-120 | sort -u
grep -hoE 'received [0-9]+ notices, want [0-9]+|deadline exceeded|test timed out.{0,40}' "${full:-$log}" | sort | uniq -c
