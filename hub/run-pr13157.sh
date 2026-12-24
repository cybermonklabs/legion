#!/bin/bash
# run-pr13157.sh <head> <prev>: the PR's registration-retry.test.ts at <head>, with <prev>'s and with
# main d1915a4e's production files; the reached unit files and the whole envoy.test.ts at <head>.
set -u
H=/legion/scratch/tmp/infra9352-tester/hub
P=$H/head13157/packages
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=$1 PREV=$2
MAIN=d1915a4eb8458c1b1530c965b74af921f317b907
R=$H/pr-${HEAD:0:8}; rm -rf "$R"; mkdir -p "$R"
PROD="pi-envoy/extensions/envoy.ts pi-envoy/src/registration-state.ts pi-envoy/src/role-topics.ts pi-envoy/src/subject-fates.ts envoy-client/src/relay-registration.ts envoy-client/src/consumer-delivery.ts"
set_code() { for f in $PROD; do git -C "$REPO" cat-file -e "$1:packages/$f" 2>/dev/null && git -C "$REPO" show "$1:packages/$f" > "$P/$f"; done; }
at_head() { for f in $PROD; do git -C "$REPO" show "$HEAD:packages/$f" | cmp -s - "$P/$f" || return 1; done; }
rr() {
  (cd "$P/pi-envoy" && timeout 1500 bun test --timeout 50000 --reporter=junit --reporter-outfile="$R/$1.xml" "${@:2}") > "$R/$1.log" 2>&1
  echo "$1 exit=$? $(date -u +%T)" >> "$R/results.txt"
}
set_code "$HEAD"; at_head || { echo "tree not at head" >> "$R/results.txt"; exit 1; }
rr rr-head extensions/registration-retry.test.ts
set_code "$PREV"; rr rr-prev extensions/registration-retry.test.ts
set_code "$MAIN"; rr rr-main extensions/registration-retry.test.ts
set_code "$HEAD"; at_head && echo "production files back at the head" >> "$R/results.txt"
rr reached src/registration-state.test.ts src/role-topics.test.ts src/subject-fates.test.ts extensions/heartbeat-registration.test.ts
rr envoy-whole extensions/envoy.test.ts
at_head && echo "production files back at the head (end)" >> "$R/results.txt"
echo "ended $(date -u +%T)" >> "$R/results.txt"
