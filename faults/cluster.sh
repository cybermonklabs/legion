#!/usr/bin/env bash
# On the build cluster, in a checkout that holds this directory as faults/: plays every manifest in shards of its own.
set -uo pipefail
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /tmp/install.txt 2>&1 || { tail -20 /tmp/install.txt; exit 1; }
export FAULT_TEST_TIMEOUT=${FAULT_TEST_TIMEOUT:-20000} FAULT_COMMAND_TIMEOUT=${FAULT_COMMAND_TIMEOUT:-240}
export REPLAY_DIR=$(mktemp -d) HERE=$PWD
SHARDS=${SHARDS:-14}
for m in "$@"; do
  for n in $(seq 0 $((SHARDS - 1))); do
    python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); json.dump(d[int(sys.argv[2])::int(sys.argv[3])],open(sys.argv[4],"w"))' "faults/$m.json" "$n" "$SHARDS" "$REPLAY_DIR/$m-$n.json"
  done
done
one() {
  export POD_LOCK=$REPLAY_DIR/$(basename "$1").lock
  : > "$POD_LOCK"
  bash faults/replay.sh "$HERE" "$(git rev-parse HEAD)" "$1" > "$1.log" 2>&1
  echo "SHARD $(basename "$1") exit $? $(grep -a '^found ' "$1.log") baseline $(grep -c '"baseline_passed": true' "${1%.json}-results.json")"
  grep -aE '^NOT FOUND|^run.py|^\(fail\)|^command time limit' "$1.log"
}
export -f one
ls "$REPLAY_DIR"/*.json | xargs -P "$SHARDS" -I{} bash -c 'one {}'
for m in "$@"; do
  python3 - "$m" "$REPLAY_DIR" <<'P'
import glob,json,re,sys
m,d=sys.argv[1:]; rows=[r for f in sorted(glob.glob(f"{d}/{m}-*-results.json")) for r in json.load(open(f))["results"]]
print("TOTAL",m,len(rows),"found",sum(bool(r["found"]) for r in rows))
for r in rows: print("ROW",m,json.dumps({k:(v if k!="details" else str(v)[:400]) for k,v in r.items() if k in("case","build","test","found","details","file")},ensure_ascii=False))
P
done
echo CLUSTER-DONE
