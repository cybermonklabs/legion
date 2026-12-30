#!/bin/bash
# newtrace.sh <probe log> <repository>: put the trace that probe.sh printed in place as the Go package's stored trace.
set -euo pipefail
out=$2/packages/envoy/modelreplay/waya/testdata/stored-copy.itf; new=$(mktemp /legion/scratch/tmp/p5work/trace.XXXXXX)
grep -A1 '^TRACE ' "$1" | tail -n 1 | base64 -d | gunzip > "$new"
python3 -I - "$new" <<'P'
import json, sys
t = json.load(open(sys.argv[1]))
print(len(t["states"]), "states:", *[s.get("mbt::actionTaken", "?") for s in t["states"]])
print("Replica:", *sorted(k for k, v in t["states"][0]["nodes"]["#map"][0][1].items()))
P
cp "$new" "$out"; ls -l "$out"
