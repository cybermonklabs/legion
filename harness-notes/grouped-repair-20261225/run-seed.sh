#!/usr/bin/env bash
set -uo pipefail
workspace=$1
seed=$2
out=$3
mkdir -p "$out"
cd "$workspace/packages/pi-envoy" || exit
if test -e "$out/results.jsonl"; then
  printf 'Refusing to append to prior results: %s\n' "$out/results.jsonl" >&2
  exit 2
fi
failed=0
for part in 1 2 3 4 5 6 7 8 9 10; do
  printf 'COMMAND: seed=%s part=%s\n' "$seed" "$part"
  ROLE_DIFFERENTIAL_SEED="$seed" ROLE_DIFFERENTIAL_RESULTS="$out/results.jsonl" \
    bun test --timeout 50000 "extensions/role-differential-part-$part.test.ts" 2>&1 | tee "$out/part-$part.log"
  result=${PIPESTATUS[0]}
  printf 'EXIT part %s: %s\n' "$part" "$result"
  if test "$result" -ne 0; then failed=1; fi
done
bun /legion/scratch/tmp/infra9352.r17/h3/summarize.ts "$out/results.jsonl" 2>&1 | tee "$out/summary.txt"
exit "$failed"
