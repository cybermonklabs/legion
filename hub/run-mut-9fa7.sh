#!/bin/bash
# run-mut-9fa7.sh: e1808e50's "one row for each recovery rule, each failing without its rule", at
# 9fa77274 with each rule removed from envoy.ts: (a) the return to a visited session recovers with an
# empty transcript; (b) an unknown row read keeps the snapshot's subjects and reads again. Runs the PR's
# two rule rows and the tester's rowfail and emptytranscript probes against each mutant and the head.
set -u
H=/legion/scratch/tmp/infra9352-tester/hub
P=$H/head9fa7/packages
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=9fa77274b39054508b02f5432ed91d433884de53
F=pi-envoy/extensions/envoy.ts
R=$H/mut-9fa77274; rm -rf "$R"; mkdir -p "$R"
at_head() { git -C "$REPO" show "$HEAD:packages/$F" | cmp -s - "$P/$F"; }
mutate() {
  git -C "$REPO" show "$HEAD:packages/$F" > "$P/$F"
  [ "$1" = head ] && return 0
  python3 - "$P/$F" "$1" <<'PY'
import sys
p, which = sys.argv[1], sys.argv[2]
s = open(p).read()
pairs = {
  "a": ("""          if (
            (context.sessionManager.getBranch?.() ?? []).length > 0 ||
            visitedSessions.has(host)
          ) {""", "          if ((context.sessionManager.getBranch?.() ?? []).length > 0) {"),
  "b": ("const undecided = !registry.known && visitedSessions.has(sessionID);", "const undecided = false;"),
}
old, new = pairs[which]
assert s.count(old) == 1, which
open(p, "w").write(s.replace(old, new))
PY
}
JS=$(mktemp -d -p "$TMPDIR"); nats-server -a 127.0.0.1 -p 47423 -js -sd "$JS" > "$R/nats.log" 2>&1 & NATS=$!
trap 'kill $NATS 2>/dev/null; rm -rf "$JS"' EXIT
sleep 1
cp "$H/tester-real-switch.ts" "$P/pi-envoy/test/"
probe() {
  local label=$1 port=$2; shift 2
  local hd; hd=$(mktemp -d -p "$TMPDIR")
  (cd "$P/pi-envoy/test" && env -i PATH="$PATH" TMPDIR="$TMPDIR" HOME="$hd" ENVOY_CONFIG_FILE="$hd/envoy.json" ENVOY_URL="http://127.0.0.1:$port" ENVOY_NATS_URL=nats://127.0.0.1:47423 PROBE_PORT="$port" "$@" timeout 120 bun --preload ../scripts/role-takeover/host-stub.ts tester-real-switch.ts) > "$R/$M-$label.out" 2>&1
  printf '%s %s exit=%s\n' "$M" "$label" "$?" >> "$R/results.txt"
  rm -rf "$hd"
}
for M in head a b; do
  mutate "$M"
  (cd "$P/pi-envoy" && timeout 900 bun test --timeout 50000 --reporter=junit --reporter-outfile="$R/$M-rows.xml" extensions/registration-retry.test.ts -t "a return to a session whose transcript is empty|a return whose read of its row fails registers the topics of its session file") > "$R/$M-rows.log" 2>&1
  echo "$M rows exit=$?" >> "$R/results.txt"
  probe rowfail-resume 49531 MODE=rowfail REASON=resume
  probe emptytranscript-resume 49532 MODE=emptytranscript REASON=resume
done
mutate head; at_head && echo "envoy.ts back at the head" >> "$R/results.txt"
rm -f "$P/pi-envoy/test/tester-real-switch.ts"
echo "ended $(date -u +%T)" >> "$R/results.txt"
