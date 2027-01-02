#!/usr/bin/env bash
# usage: bazel.sh <pushed commit> <name> <label>... : a Job that runs these Bazel test labels, then their results
set -u
c=$1 n=$2; shift 2; o=/legion/scratch/tmp/er-tools/out-$n; mkdir -p "$o"; l=(); for t in "$@"; do l+=(--bazel "$t"); done
for _ in 1 2 3 4 5; do
  : > "$o/log"
  timeout 3300 "$LEGION_REMOTE_TEST" --ref "$c" --mem 24Gi --cpus 8 --out "$o/log" "${l[@]}" > "$o/client" 2>&1
  code=$?; [ "$code" = 70 ] && ! grep -q 'runs the test' "$o/client" && sleep 5 && continue
  break
done
echo "$n exit $code at $c; $(grep -a -h -o 'log copied to gs://[^ ]*' "$o/log" "$o/client" | tail -1)"
grep -a -E '^//.* (PASSED|FAILED|TIMEOUT|FLAKY|NO STATUS|FAILED TO BUILD)|^Executed |^ERROR' "$o/log" | cut -c1-220 | sort -u
