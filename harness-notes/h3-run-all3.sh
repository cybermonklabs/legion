#!/usr/bin/env bash
# run-all3.sh TREE LABEL: the proof rows, then seeds 1, 2 and 3 (400 sequences each, ten parts), with logs under h3/LABEL.
tree=$1
label=$2
out=/legion/scratch/tmp/infra9352.r17/h3/$label
mkdir -p "$out"
cd "$tree/packages/pi-envoy" || exit 1
echo "tree $(git -C "$tree" rev-parse HEAD) envoy.ts $(sha256sum extensions/envoy.ts | cut -c1-16) harness $(sha256sum test/role-differential.ts | cut -c1-16) rows $(sha256sum extensions/role-differential.test.ts | cut -c1-16)" > "$out/tree.txt"
began=$(date +%s)
flock /legion/scratch/tmp/infra9352.bun.lock timeout 900 \
  bun test --timeout 50000 extensions/role-differential.test.ts > "$out/rows.log" 2>&1
echo "rows exit $? $(grep -E '^ *[0-9]+ (pass|fail)' "$out/rows.log" | tr '\n' ' ') wall $(( $(date +%s) - began ))s"
for seed in 1 2 3; do
  /legion/scratch/tmp/infra9352.r17/h3/run-seed.sh "$tree" "$seed" "$out/s$seed" > "$out/s$seed.out" 2>&1
  echo "seed $seed: $(grep -E '^seconds|^unexplained' "$out/s$seed.out" | tr '\n' ' ')"
done
echo "total wall $(( $(date +%s) - began ))s"
