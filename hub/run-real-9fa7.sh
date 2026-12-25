#!/bin/bash
# run-real-9fa7.sh <head>: the real-extension switch probes (hub/tester-real-switch.ts) against a
# local nats-server, at <head> and with main a1e28d8b's production files, in the 9fa77274 tree.
set -u
H=/legion/scratch/tmp/infra9352-tester/hub
P=$H/head9fa7/packages
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=$1
MAIN=a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7
R=$H/real-${HEAD:0:8}; rm -rf "$R"; mkdir -p "$R/head" "$R/main"
PROD="pi-envoy/extensions/envoy.ts pi-envoy/src/registration-state.ts pi-envoy/src/role-topics.ts envoy-client/src/relay-registration.ts envoy-client/src/consumer-delivery.ts"
set_code() { for f in $PROD; do git -C "$REPO" cat-file -e "$1:packages/$f" 2>/dev/null && git -C "$REPO" show "$1:packages/$f" > "$P/$f"; done; }
at_head() { for f in $PROD; do git -C "$REPO" show "$HEAD:packages/$f" | cmp -s - "$P/$f" || return 1; done; }
JS=$(mktemp -d -p "$TMPDIR"); nats-server -a 127.0.0.1 -p 47422 -js -sd "$JS" > "$R/nats.log" 2>&1 & NATS=$!
trap 'kill $NATS 2>/dev/null; rm -rf "$JS"' EXIT
sleep 1
cp "$H/tester-real-switch.ts" "$P/pi-envoy/test/"
probe() {
  local label=$1 port=$2; shift 2
  local hd; hd=$(mktemp -d -p "$TMPDIR")
  (cd "$P/pi-envoy/test" && env -i PATH="$PATH" TMPDIR="$TMPDIR" HOME="$hd" ENVOY_CONFIG_FILE="$hd/envoy.json" ENVOY_URL="http://127.0.0.1:$port" ENVOY_NATS_URL=nats://127.0.0.1:47422 PROBE_PORT="$port" "$@" timeout 120 bun --preload ../scripts/role-takeover/host-stub.ts tester-real-switch.ts) > "$R/$PASS/$label.out" 2>&1
  printf '%s exit=%s\n' "$label" "$?" >> "$R/$PASS/results.txt"
  rm -rf "$hd"
}
probes() {
  local pids=()
  probe own-new 49501 MODE=own REASON=new & pids+=($!)
  probe own-resume 49502 MODE=own REASON=resume & pids+=($!)
  wait "${pids[@]}"; pids=()
  probe toolaba-new 49503 MODE=toolaba REASON=new & pids+=($!)
  probe toolaba-resume 49504 MODE=toolaba REASON=resume & pids+=($!)
  probe toolaba-noswitch 49505 MODE=toolaba SWITCH=0 & pids+=($!)
  wait "${pids[@]}"; pids=()
  probe tool403-new 49506 MODE=tool403 REASON=new & pids+=($!)
  probe tool403-resume 49507 MODE=tool403 REASON=resume & pids+=($!)
  probe tool403-noswitch 49508 MODE=tool403 SWITCH=0 & pids+=($!)
  wait "${pids[@]}"; pids=()
  probe replay503-new 49509 MODE=replay FAIL=503 REASON=new & pids+=($!)
  probe replay503-resume 49510 MODE=replay FAIL=503 REASON=resume & pids+=($!)
  probe replaynone-resume 49511 MODE=replay FAIL=none REASON=resume & pids+=($!)
  wait "${pids[@]}"; pids=()
  probe wire-new 49512 MODE=wire REASON=new & pids+=($!)
  probe wire-resume 49513 MODE=wire REASON=resume & pids+=($!)
  wait "${pids[@]}"; pids=()
  probe rolefork 49514 MODE=rolefork ENVOY_ROLE_TOPICS='{"legion-controller":["notifications.team.tester-role-t"]}' & pids+=($!)
  wait "${pids[@]}"; pids=()
  probe rowfail-new 49515 MODE=rowfail REASON=new & pids+=($!)
  probe rowfail-resume 49516 MODE=rowfail REASON=resume & pids+=($!)
  wait "${pids[@]}"; pids=()
  probe emptytranscript-new 49517 MODE=emptytranscript REASON=new & pids+=($!)
  probe emptytranscript-resume 49518 MODE=emptytranscript REASON=resume & pids+=($!)
  wait "${pids[@]}"; pids=()
}
set_code "$HEAD"; at_head || { echo "tree not at head" > "$R/results.txt"; exit 1; }
PASS=head; probes
set_code "$MAIN"; PASS=main; probes
set_code "$HEAD"; at_head && echo "production files back at the head" >> "$R/results.txt"
rm -f "$P/pi-envoy/test/tester-real-switch.ts"
