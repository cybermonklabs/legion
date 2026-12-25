#!/bin/bash
set -u
H=/legion/scratch/tmp/infra9352-tester/hub
P=$H/head9fa7/packages
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=9fa77274b39054508b02f5432ed91d433884de53
MAIN=a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7
F=pi-envoy/extensions/envoy.ts
R=$H/entries-9fa77274; rm -rf "$R"; mkdir -p "$R"
JS=$(mktemp -d -p "$TMPDIR"); nats-server -a 127.0.0.1 -p 47424 -js -sd "$JS" > "$R/nats.log" 2>&1 & NATS=$!
trap 'kill $NATS 2>/dev/null; rm -rf "$JS"' EXIT
sleep 1
cp "$H/tester-real-switch.ts" "$P/pi-envoy/test/"
probe() {
  local label=$1 port=$2; shift 2
  local hd; hd=$(mktemp -d -p "$TMPDIR")
  (cd "$P/pi-envoy/test" && env -i PATH="$PATH" TMPDIR="$TMPDIR" HOME="$hd" ENVOY_CONFIG_FILE="$hd/envoy.json" ENVOY_URL="http://127.0.0.1:$port" ENVOY_NATS_URL=nats://127.0.0.1:47424 PROBE_PORT="$port" "$@" timeout 120 bun --preload ../scripts/role-takeover/host-stub.ts tester-real-switch.ts) > "$R/$PASS-$label.out" 2>&1
  printf '%s %s exit=%s\n' "$PASS" "$label" "$?" >> "$R/results.txt"
  rm -rf "$hd"
}
for PASS in head main; do
  git -C "$REPO" show "$([ $PASS = head ] && echo $HEAD || echo $MAIN):packages/$F" > "$P/$F"
  probe wire-resume 49541 MODE=wire REASON=resume
  probe rowfail-resume 49542 MODE=rowfail REASON=resume
done
git -C "$REPO" show "$HEAD:packages/$F" > "$P/$F"
git -C "$REPO" show "$HEAD:packages/$F" | cmp -s - "$P/$F" && echo "envoy.ts back at the head" >> "$R/results.txt"
rm -f "$P/pi-envoy/test/tester-real-switch.ts"
