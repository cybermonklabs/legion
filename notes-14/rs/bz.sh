#!/bin/bash
# usage: bz.sh <sha> <log> <label...>   runs the labels in one Job, and tries again while no Job could be made
sha=$1 log=$2; shift 2; a=(); for l in "$@"; do a+=(--bazel "$l"); done
for i in 1 2 3 4 5; do
  rm -f "$log"
  "$LEGION_REMOTE_TEST" --ref $sha --cpus 16 --cpu-request 16 --mem 48Gi --work-disk 96Gi "${a[@]}" --out "$log" > "$log.out" 2>&1; e=$?
  grep -q 'job builds/legion-rt' "$log.out" && break
  echo "try $i: exit $e: $(tail -1 "$log.out" | cut -c1-200)"; sleep 10
done
echo "exit $e"; grep -aE '(FAILED|TIMEOUT|NO STATUS|FLAKY|FAILED TO BUILD)' "$log" | sort -u | tail -40 | cut -c1-200; grep -aE '^Executed|PASSED' "$log" | tail -4 | cut -c1-200
