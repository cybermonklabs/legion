#!/bin/bash
# run-34a3-all.sh: #13157 at 34a35e2f in hub/head34a3 (the head with harness 23e6c0b1's files laid on):
# the real-extension set at the head and with main a1e28d8b's production files; the recovery-rule
# mutants (a: localOnlyFollows.has(host) out of the opening's recovery condition; b: no interestRowCheck
# re-read) against the PR's two rule rows and the rowfail/emptytranscript probes; the PR's
# registration-retry.test.ts at the head and with main's production files; the harness: the tester's
# orders, the named rows, seeds 1, 2 and 3 with verdict records; main against main (named, seed 1).
set -u
H=/legion/scratch/tmp/infra9352-tester/hub
P=$H/head34a3/packages
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=34a35e2fdb3bed725695314e8a895c45922519b8
MAIN=a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7
R=$H/r34a3; rm -rf "$R"; mkdir -p "$R/real/head" "$R/real/main" "$R/mut" "$R/pr" "$R/harness" "$R/mainmain"
PROD="pi-envoy/extensions/envoy.ts pi-envoy/src/registration-state.ts envoy-client/src/transport.ts"
set_code() { for f in $PROD; do git -C "$REPO" show "$1:packages/$f" > "$P/$f"; done; }
at_head() { for f in $PROD; do git -C "$REPO" show "$HEAD:packages/$f" | cmp -s - "$P/$f" || return 1; done; }
log() { echo "$* $(date -u +%T)" >> "$R/results.txt"; }
at_head || { log "tree not at head"; exit 1; }
JS=$(mktemp -d -p "$TMPDIR"); nats-server -a 127.0.0.1 -p 47422 -js -sd "$JS" > "$R/nats.log" 2>&1 & NATS=$!
trap 'kill $NATS 2>/dev/null; rm -rf "$JS"; rm -f "$P/pi-envoy/test/tester-real-switch.ts" "$P/pi-envoy/extensions/tester-differential.test.ts"' EXIT
sleep 1
cp "$H/tester-real-switch.ts" "$P/pi-envoy/test/"
probe() {
  local out=$1 label=$2 port=$3; shift 3
  local hd; hd=$(mktemp -d -p "$TMPDIR")
  (cd "$P/pi-envoy/test" && env -i PATH="$PATH" TMPDIR="$TMPDIR" HOME="$hd" ENVOY_CONFIG_FILE="$hd/envoy.json" ENVOY_URL="http://127.0.0.1:$port" ENVOY_NATS_URL=nats://127.0.0.1:47422 PROBE_PORT="$port" "$@" timeout 120 bun --preload ../scripts/role-takeover/host-stub.ts tester-real-switch.ts) > "$out/$label.out" 2>&1
  printf '%s exit=%s\n' "$label" "$?" >> "$out/results.txt"
  rm -rf "$hd"
}
probes() {
  local o=$1 pids=()
  probe $o own-new 49501 MODE=own REASON=new & pids+=($!); probe $o own-resume 49502 MODE=own REASON=resume & pids+=($!); wait "${pids[@]}"; pids=()
  probe $o toolaba-new 49503 MODE=toolaba REASON=new & pids+=($!); probe $o toolaba-resume 49504 MODE=toolaba REASON=resume & pids+=($!); probe $o toolaba-noswitch 49505 MODE=toolaba SWITCH=0 & pids+=($!); wait "${pids[@]}"; pids=()
  probe $o tool403-new 49506 MODE=tool403 REASON=new & pids+=($!); probe $o tool403-resume 49507 MODE=tool403 REASON=resume & pids+=($!); probe $o tool403-noswitch 49508 MODE=tool403 SWITCH=0 & pids+=($!); wait "${pids[@]}"; pids=()
  probe $o replay503-new 49509 MODE=replay FAIL=503 REASON=new & pids+=($!); probe $o replay503-resume 49510 MODE=replay FAIL=503 REASON=resume & pids+=($!); probe $o replaynone-resume 49511 MODE=replay FAIL=none REASON=resume & pids+=($!); wait "${pids[@]}"; pids=()
  probe $o wire-new 49512 MODE=wire REASON=new & pids+=($!); probe $o wire-resume 49513 MODE=wire REASON=resume & pids+=($!); wait "${pids[@]}"; pids=()
  probe $o rolefork 49514 MODE=rolefork ENVOY_ROLE_TOPICS='{"legion-controller":["notifications.team.tester-role-t"]}' & pids+=($!); wait "${pids[@]}"; pids=()
  probe $o rowfail-new 49515 MODE=rowfail REASON=new & pids+=($!); probe $o rowfail-resume 49516 MODE=rowfail REASON=resume & pids+=($!); wait "${pids[@]}"; pids=()
  probe $o emptytranscript-new 49517 MODE=emptytranscript REASON=new & pids+=($!); probe $o emptytranscript-resume 49518 MODE=emptytranscript REASON=resume & pids+=($!); wait "${pids[@]}"; pids=()
  probe $o owed 49519 MODE=owed & pids+=($!); probe $o owedlate 49520 MODE=owedlate & pids+=($!); probe $o podrole 49521 MODE=podrole & pids+=($!); wait "${pids[@]}"; pids=()
}
probes "$R/real/head"; log "real head done"
set_code "$MAIN"; probes "$R/real/main"; log "real main done"
set_code "$HEAD"; at_head || { log "tree not back at head"; exit 1; }
rr() {
  local out=$1 label=$2; shift 2
  (cd "$P/pi-envoy" && timeout 1500 bun test --timeout 50000 --reporter=junit --reporter-outfile="$out/$label.xml" "$@") > "$out/$label.log" 2>&1
  log "$label exit=$?"
}
mutate() {
  set_code "$HEAD"; [ "$1" = head ] && return 0
  python3 - "$P/pi-envoy/extensions/envoy.ts" "$1" <<'PY'
import sys
p, which = sys.argv[1], sys.argv[2]
s = open(p).read()
pairs = {
  "a": ("""          if (
            (context.sessionManager.getBranch?.() ?? []).length > 0 ||
            localOnlyFollows.has(host)
          ) {""", "          if ((context.sessionManager.getBranch?.() ?? []).length > 0) {"),
  "b": ('interestRowCheck = !registry.known && localOnlyFollows.has(sessionID) ? sessionID : "";', 'interestRowCheck = "";'),
}
old, new = pairs[which]
assert s.count(old) == 1, which
open(p, "w").write(s.replace(old, new))
PY
}
for M in head a b; do
  mutate "$M" || { log "mutant $M did not apply"; continue; }
  rr "$R/mut" "$M-rows" extensions/registration-retry.test.ts -t "a return to a session whose transcript is empty|a return whose read of its row fails registers the topics its session file records"
  mkdir -p "$R/mut/$M"; probe "$R/mut/$M" rowfail-resume 49531 MODE=rowfail REASON=resume; probe "$R/mut/$M" emptytranscript-resume 49532 MODE=emptytranscript REASON=resume
done
set_code "$HEAD"; at_head || { log "tree not back at head"; exit 1; }
rr "$R/pr" rr-head extensions/registration-retry.test.ts
set_code "$MAIN"; rr "$R/pr" rr-main extensions/registration-retry.test.ts
set_code "$HEAD"; at_head || { log "tree not back at head"; exit 1; }
rr "$R/pr" reached src/registration-state.test.ts src/role-topics.test.ts extensions/heartbeat-registration.test.ts
cp "$H/tester-differential.test.ts" "$P/pi-envoy/extensions/"
rr "$R/harness" orders extensions/tester-differential.test.ts
rm -f "$P/pi-envoy/extensions/tester-differential.test.ts"
rr "$R/harness" named extensions/role-differential.test.ts
for s in 1 2 3; do for p in 1 2 3 4 5 6 7 8 9 10; do
  (cd "$P/pi-envoy" && env ROLE_DIFFERENTIAL_SEED=$s ROLE_DIFFERENTIAL_RESULTS="$R/harness/seed$s.jsonl" timeout 1200 bun test --timeout 600000 --reporter=junit --reporter-outfile="$R/harness/seed$s-part$p.xml" extensions/role-differential-part-$p.test.ts) > "$R/harness/seed$s-part$p.log" 2>&1
  log "seed$s-part$p exit=$?"
done; done
for f in extensions/envoy.ts src/registration-state.ts src/role-topics.ts; do git -C "$REPO" show "$MAIN:packages/pi-envoy/$f" > "$P/pi-envoy/$f"; done
git -C "$REPO" show "$MAIN:packages/envoy-client/src/transport.ts" > "$P/envoy-client/src/transport.ts"
log "main against main: the tree's pi-envoy production files and transport.ts are main's"
rr "$R/mainmain" named extensions/role-differential.test.ts
for p in 1 2 3 4 5 6 7 8 9 10; do
  (cd "$P/pi-envoy" && env ROLE_DIFFERENTIAL_SEED=1 ROLE_DIFFERENTIAL_RESULTS="$R/mainmain/seed1.jsonl" timeout 1200 bun test --timeout 600000 --reporter=junit --reporter-outfile="$R/mainmain/seed1-part$p.xml" extensions/role-differential-part-$p.test.ts) > "$R/mainmain/seed1-part$p.log" 2>&1
  log "mainmain seed1-part$p exit=$?"
done
set_code "$HEAD"; git -C "$REPO" show "$HEAD:packages/pi-envoy/src/role-topics.ts" > "$P/pi-envoy/src/role-topics.ts"
at_head && log "production files back at the head"
log ended
