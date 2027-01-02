#!/usr/bin/env bash
set -u
name=$1 ref=$2; shift 2
log="/legion/scratch/tmp/i8524/job-$name.log"
args=(); for l in "$@"; do args+=(--bazel "$l"); done
"$LEGION_REMOTE_TEST" --ref "$ref" "${args[@]}" > "$log" 2>&1
echo "$name exit $?"
echo "passed: $(grep -cE '^//.* PASSED' "$log")"
grep -hE '^//.* (FAILED|TIMEOUT|FLAKY|NO STATUS)' "$log" | cut -c1-220 | sort -u | head -60
grep -hE '^\s*--- FAIL|^ERROR|^packages.*\.go:[0-9]+:[0-9]+:' "$log" | cut -c1-240 | sort -u | head -60
grep -oE "^Executed .*|legion-remote-test: (exit|the runner stopped|job builds).{0,200}" "$log"
