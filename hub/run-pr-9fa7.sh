#!/bin/bash
# run-pr-9fa7.sh: #13157's registration-retry.test.ts at 9fa77274 and with main a1e28d8b's envoy.ts
# (the head's only production change), then the reached unit files and envoy.test.ts at the head.
set -u
H=/legion/scratch/tmp/infra9352-tester/hub
P=$H/head9fa7/packages
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=9fa77274b39054508b02f5432ed91d433884de53
MAIN=a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7
R=$H/pr-9fa77274; rm -rf "$R"; mkdir -p "$R"
F=pi-envoy/extensions/envoy.ts
set_code() { git -C "$REPO" show "$1:packages/$F" > "$P/$F"; }
at_head() { git -C "$REPO" show "$HEAD:packages/$F" | cmp -s - "$P/$F"; }
prod_diff() { git -C "$REPO" diff --name-only "$MAIN" "$HEAD" -- packages | grep -vE '(_test|\.test)\.ts$|\.md$|\.yaml$'; }
echo "production files that differ from main: $(prod_diff | tr '\n' ' ')" >> "$R/results.txt"
rr() {
  (cd "$P/pi-envoy" && timeout 1500 bun test --timeout 50000 --reporter=junit --reporter-outfile="$R/$1.xml" "${@:2}") > "$R/$1.log" 2>&1
  echo "$1 exit=$? $(date -u +%T)" >> "$R/results.txt"
}
at_head || { echo "tree not at head" >> "$R/results.txt"; exit 1; }
rr rr-head extensions/registration-retry.test.ts
set_code "$MAIN"; rr rr-main extensions/registration-retry.test.ts
set_code "$HEAD"; at_head && echo "envoy.ts back at the head" >> "$R/results.txt"
rr reached src/registration-state.test.ts src/role-topics.test.ts extensions/heartbeat-registration.test.ts
rr envoy-whole extensions/envoy.test.ts
at_head && echo "envoy.ts at the head (end)" >> "$R/results.txt"
echo "ended $(date -u +%T)" >> "$R/results.txt"
