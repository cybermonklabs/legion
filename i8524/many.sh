#!/usr/bin/env bash
set -u
name=$1 ref=$2; shift 2
log="/legion/scratch/tmp/fix7344/job-$name.log"
args=(); for l in "$@"; do args+=(--bazel "$l"); done
"$LEGION_REMOTE_TEST" --ref "$ref" "${args[@]}" > "$log" 2>&1
echo "$name exit $?"
grep -hE '^//.* (PASSED|FAILED|TIMEOUT|FLAKY)' "$log" | cut -c1-200 | sort -u
grep -hE '^\s*--- FAIL' "$log" | grep -v '/' | sort -u | cut -c1-200
grep -oE '^Executed .*|legion-remote-test: (exit|usage|job builds).{0,200}' "$log"
