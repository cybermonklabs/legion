#!/usr/bin/env bash
set -u
name=$1 ref=$2 label=$3; shift 3
log="/legion/scratch/tmp/fix7344/job-$name.log"
"$LEGION_REMOTE_TEST" --ref "$ref" --bazel "$label" "$@" > "$log" 2>&1
echo "$name exit $?"
grep -hE '^//.* (PASSED|FAILED|TIMEOUT|FLAKY)' "$log" | cut -c1-200 | sort -u | grep -v PASSED
grep -hE '^\s*--- FAIL' "$log" | sort -u | cut -c1-200
grep -oE '^Executed .*|legion-remote-test: (exit|usage|job builds).{0,200}' "$log"
