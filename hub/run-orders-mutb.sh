#!/bin/bash
set -u
H=/legion/scratch/tmp/infra9352-tester/hub; P=$H/head9fa7/packages; REPO=/legion/workspaces/cybermonklabs/legion/infra-9352; HEAD=9fa77274b39054508b02f5432ed91d433884de53; R=$H/harness-9fa77274
F=$P/pi-envoy/extensions/envoy.ts
git -C "$REPO" show "$HEAD:packages/pi-envoy/extensions/envoy.ts" > "$F"
python3 - "$F" <<'PY'
import sys
p=sys.argv[1]; s=open(p).read()
old="const undecided = !registry.known && visitedSessions.has(sessionID);"
assert s.count(old)==1
open(p,"w").write(s.replace(old,"const undecided = false;"))
PY
cp "$H/tester-differential.test.ts" "$P/pi-envoy/extensions/"
(cd "$P/pi-envoy" && timeout 1200 bun test --timeout 600000 extensions/tester-differential.test.ts -t "rule \(b\)") > "$R/orders-mutb.log" 2>&1
echo "orders-mutb exit=$? $(date -u +%T)" >> "$R/results.txt"
rm -f "$P/pi-envoy/extensions/tester-differential.test.ts"
git -C "$REPO" show "$HEAD:packages/pi-envoy/extensions/envoy.ts" > "$F"
git -C "$REPO" show "$HEAD:packages/pi-envoy/extensions/envoy.ts" | cmp -s - "$F" && echo "envoy.ts back at the head" >> "$R/results.txt"
