#!/usr/bin/env bash
set -u
name=$1; shift
args=(); while read -r l; do args+=(--bazel "$l"); done < "/legion/scratch/tmp/fix7344/run-$name.txt"
"$LEGION_REMOTE_TEST" --ref 17f13f2ef612ebb0b897765125a404939b8ccf43 "${args[@]}" "$@" > "/legion/scratch/tmp/fix7344/job-$name.log" 2>&1
echo "$name exit $?"
grep -cE '^//.* PASSED' "/legion/scratch/tmp/fix7344/job-$name.log"
grep -E '^//.* (FAILED|TIMEOUT|FLAKY|NO STATUS)' "/legion/scratch/tmp/fix7344/job-$name.log" | sort -u
grep -E 'legion-remote-test: (exit|job builds|not tested)' "/legion/scratch/tmp/fix7344/job-$name.log" | cut -c1-260
