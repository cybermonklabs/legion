#!/bin/bash
# run-34a3-more.sh: the deep review's order (5) on the real extension: own-unrecorded (A's replay-state
# writes dropped) and its control, at 34a35e2f and with main a1e28d8b's production files.
set -u
H=/legion/scratch/tmp/infra9352-tester/hub
P=$H/head34a3/packages
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=34a35e2fdb3bed725695314e8a895c45922519b8
MAIN=a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7
R=$H/r34a3-more; rm -rf "$R"; mkdir -p "$R/head" "$R/main"
PROD="pi-envoy/extensions/envoy.ts pi-envoy/src/registration-state.ts envoy-client/src/transport.ts"
set_code() { for f in $PROD; do git -C "$REPO" show "$1:packages/$f" > "$P/$f"; done; }
at_head() { for f in $PROD; do git -C "$REPO" show "$HEAD:packages/$f" | cmp -s - "$P/$f" || return 1; done; }
at_head || { echo "tree not at head" >> "$R/results.txt"; exit 1; }
JS=$(mktemp -d -p "$TMPDIR"); nats-server -a 127.0.0.1 -p 47424 -js -sd "$JS" > "$R/nats.log" 2>&1 & NATS=$!
trap 'kill $NATS 2>/dev/null; rm -rf "$JS"; rm -f "$P/pi-envoy/test/tester-real-switch.ts"' EXIT
sleep 1
cp "$H/tester-real-switch.ts" "$P/pi-envoy/test/"
probe() {
  local out=$1 label=$2 port=$3; shift 3
  local hd; hd=$(mktemp -d -p "$TMPDIR")
  (cd "$P/pi-envoy/test" && env -i PATH="$PATH" TMPDIR="$TMPDIR" HOME="$hd" ENVOY_CONFIG_FILE="$hd/envoy.json" ENVOY_URL="http://127.0.0.1:$port" ENVOY_NATS_URL=nats://127.0.0.1:47424 PROBE_PORT="$port" "$@" timeout 120 bun --preload ../scripts/role-takeover/host-stub.ts tester-real-switch.ts) > "$out/$label.out" 2>&1
  printf '%s exit=%s\n' "$label" "$?" >> "$out/results.txt"
  rm -rf "$hd"
}
both() {
  local o=$1 pids=()
  probe $o ownunrecorded 49541 MODE=ownunrecorded ENVOY_ROLE_TOPICS='{"legion-controller":["notifications.team.tester-role-t"]}' & pids+=($!)
  probe $o ownrecorded 49542 MODE=ownrecorded ENVOY_ROLE_TOPICS='{"legion-controller":["notifications.team.tester-role-t"]}' & pids+=($!)
  wait "${pids[@]}"
}
both "$R/head"
set_code "$MAIN"; both "$R/main"
set_code 9fa77274b39054508b02f5432ed91d433884de53
(cd "$P/pi-envoy" && timeout 1500 bun test --timeout 50000 --reporter=junit --reporter-outfile="$R/rr-9fa7.xml" extensions/registration-retry.test.ts) > "$R/rr-9fa7.log" 2>&1
echo "rr-9fa7 (the head's registration-retry.test.ts on 9fa77274's production files) exit=$?" >> "$R/results.txt"
set_code "$HEAD"; at_head && echo "production files back at the head" >> "$R/results.txt"
echo "ended $(date -u +%T)" >> "$R/results.txt"
