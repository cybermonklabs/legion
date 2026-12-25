#!/usr/bin/env bash
set -uo pipefail
root=/legion/scratch/tmp/infra9352-joint.CBBnv5
workspace=/legion/scratch/tmp/infra9352.r17/wfix13157
failed=0
for seed in 1 2 3 5; do
  flock -o /legion/scratch/tmp/infra9352.build.lock bash "$root/run-seed.sh" "$workspace" "$seed" "$root/seed-final-$seed"
  result=$?
  printf 'SEED %s EXIT %s\n' "$seed" "$result"
  if test "$result" -ne 0; then failed=1; fi
done
exit "$failed"
