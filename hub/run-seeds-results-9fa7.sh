#!/bin/bash
set -u
H=/legion/scratch/tmp/infra9352-tester/hub
P=$H/head9fa7/packages
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
R=$H/harness-9fa77274/verdicts; rm -rf "$R"; mkdir -p "$R"
git -C "$REPO" show "9fa77274b39054508b02f5432ed91d433884de53:packages/pi-envoy/extensions/envoy.ts" | cmp -s - "$P/pi-envoy/extensions/envoy.ts" || { echo "envoy.ts not at the head" >> "$R/results.txt"; exit 1; }
for s in 1 2; do for p in 1 2 3 4 5 6 7 8 9 10; do
  (cd "$P/pi-envoy" && env ROLE_DIFFERENTIAL_SEED=$s ROLE_DIFFERENTIAL_RESULTS="$R/seed$s.jsonl" timeout 1200 bun test --timeout 600000 extensions/role-differential-part-$p.test.ts) > "$R/seed$s-part$p.log" 2>&1
  echo "seed$s-part$p exit=$? $(date -u +%T)" >> "$R/results.txt"
done; done
echo "ended $(date -u +%T)" >> "$R/results.txt"
