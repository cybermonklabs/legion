#!/usr/bin/env bash
set -euo pipefail
work=$1; pids=()
trap 'kill "${pids[@]}" 2>/dev/null || true' EXIT
fail() { echo "FAIL $*"; exit 1; }
start_process() { local name=$1; shift; "$@" >"$work/logs/$name.log" 2>&1 & pids+=($!); }
until_true() { local s=$1 what=$2; shift 2; for ((i = 0; i < s * 4; i++)); do if "$@" 2>/dev/null; then return 0; fi; sleep 0.25; done; fail "waited for $what"; }
nats_config=()
HOST_RECORDS_NATS_COPIES=3
source "$work/block1.sh"
start_process nats "$work/bin/natsd" -a 127.0.0.1 -p -1 -m -1 -js -store_dir "$work/nats-store" "${nats_config[@]}"
addr() { grep -o "$1.*" "$work/logs/nats.log" | grep -oE '127\.0\.0\.1:[0-9]+' | head -1 | grep .; }
until_true 20 'client port' addr 'Listening for client connections on'
until_true 20 'monitor' addr 'Starting http monitor on'
nats_monitor="http://$(addr 'Starting http monitor on')"
source "$work/block2.sh"
echo "three servers: $(curl -s "$nats_monitor/jsz" | jq -c .meta_cluster | cut -c1-200)"
python3 -I - "$(addr 'Listening for client connections on')" <<'P'
import json, socket, sys, time
h, p = sys.argv[1].split(":"); s = socket.create_connection((h, int(p)), 10); f = s.makefile("rb"); f.readline()
s.sendall(b'CONNECT {"verbose":false,"pedantic":false}\r\nSUB _r.> 1\r\n')
def ask(subject, body):
    b = json.dumps(body).encode(); s.sendall(b"PUB %s _r.1 %d\r\n%s\r\n" % (subject.encode(), len(b), b))
    while True:
        l = f.readline()
        if l.startswith(b"PING"): s.sendall(b"PONG\r\n"); continue
        if l.startswith(b"MSG"):
            n = int(l.split()[-1]); d = f.read(n + 2)[:-2]; return json.loads(d)
a = ask("$JS.API.STREAM.CREATE.S", {"name": "S", "subjects": ["s.>"], "num_replicas": 1, "storage": "file"}); print("one copy:", a.get("error") or a["config"]["num_replicas"])
a = ask("$JS.API.STREAM.UPDATE.S", {"name": "S", "subjects": ["s.>"], "num_replicas": 3, "storage": "file"}); print("three copies:", a.get("error") or a["config"]["num_replicas"])
for _ in range(40):
    r = (ask("$JS.API.STREAM.INFO.S", {}).get("cluster") or {}).get("replicas") or []
    if len(r) == 2 and all(x["current"] for x in r): break
    time.sleep(.5)
print("replicas:", [(x["name"], x["current"]) for x in r])
P
