#!/usr/bin/env bash
# run-seed.sh TREE SEED OUTDIR: the ten parts of one seed's 400 sequences, each under the bun lock, then the summary.
tree=$1
seed=$2
out=$3
mkdir -p "$out"
rm -f "$out/results.jsonl"
cd "$tree/packages/pi-envoy" || exit 1
began=$(date +%s)
for part in 1 2 3 4 5 6 7 8 9 10; do
  ROLE_DIFFERENTIAL_SEED=$seed ROLE_DIFFERENTIAL_RESULTS="$out/results.jsonl" \
    flock /legion/scratch/tmp/infra9352.bun.lock timeout 900 \
    bun test --timeout 50000 "extensions/role-differential-part-$part.test.ts" > "$out/part-$part.log" 2>&1
  echo "part $part exit $? $(grep -E '^ *[0-9]+ (pass|fail)' "$out/part-$part.log" | tr '\n' ' ')"
done
echo "seconds: $(( $(date +%s) - began ))"
bun /legion/scratch/tmp/infra9352.r17/h3/summarize.ts "$out/results.jsonl" > "$out/summary.txt"
cat "$out/summary.txt"
