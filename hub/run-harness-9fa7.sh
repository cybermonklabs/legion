#!/bin/bash
# run-harness-9fa7.sh: the differential harness (bf6ec2bb's files) over 9fa77274 in the pod with Bun:
# the tester's orders, the harness's named rows, and seeds 1 and 2 in their 10 parts each.
set -u
H=/legion/scratch/tmp/infra9352-tester/hub
P=$H/head9fa7/packages
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=9fa77274b39054508b02f5432ed91d433884de53
R=$H/harness-9fa77274; rm -rf "$R"; mkdir -p "$R"
git -C "$REPO" show "$HEAD:packages/pi-envoy/extensions/envoy.ts" | cmp -s - "$P/pi-envoy/extensions/envoy.ts" || { echo "envoy.ts not at the head" >> "$R/results.txt"; exit 1; }
t() {
  local label=$1; shift
  (cd "$P/pi-envoy" && env "$@" timeout 1200 bun test --timeout 600000 --reporter=junit --reporter-outfile="$R/$label.xml" "${FILES[@]}") > "$R/$label.log" 2>&1
  echo "$label exit=$? $(date -u +%T)" >> "$R/results.txt"
}
cp "$H/tester-differential.test.ts" "$P/pi-envoy/extensions/"
FILES=(extensions/tester-differential.test.ts); t orders X=1
rm -f "$P/pi-envoy/extensions/tester-differential.test.ts"
FILES=(extensions/role-differential.test.ts); t named X=1
for s in 1 2; do for p in 1 2 3 4 5 6 7 8 9 10; do FILES=(extensions/role-differential-part-$p.test.ts); t seed$s-part$p ROLE_DIFFERENTIAL_SEED=$s; done; done
echo "ended $(date -u +%T)" >> "$R/results.txt"
