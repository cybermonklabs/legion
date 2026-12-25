#!/bin/bash
set -u
H=/legion/scratch/tmp/infra9352-tester/hub
P=$H/head9fa7/packages
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
R=$H/harness-9fa77274
git -C "$REPO" show "9fa77274b39054508b02f5432ed91d433884de53:packages/pi-envoy/extensions/envoy.ts" | cmp -s - "$P/pi-envoy/extensions/envoy.ts" || { echo "orders2: envoy.ts not at the head" >> "$R/results.txt"; exit 1; }
cp "$H/tester-differential.test.ts" "$P/pi-envoy/extensions/"
(cd "$P/pi-envoy" && timeout 1200 bun test --timeout 600000 --reporter=junit --reporter-outfile="$R/orders2.xml" extensions/tester-differential.test.ts) > "$R/orders2.log" 2>&1
echo "orders2 exit=$? $(date -u +%T)" >> "$R/results.txt"
rm -f "$P/pi-envoy/extensions/tester-differential.test.ts"
