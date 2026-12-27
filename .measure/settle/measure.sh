#!/bin/bash
# measure.sh <ours root> <main root> <measure test> [rounds]: four writes of a pull request through the intake, ours and main in turns.
# It needs DISPATCH_TEST_DATABASE_URL, Go and Python 3, puts the test into both trees while it builds, and takes it out again.
set -uo pipefail
ours=$1 main=$2 test=$3 rounds=${4:-24}
work=$(mktemp -d "${TMPDIR:-/tmp}/settle-cost.XXXXXX"); export MEASURE_DIR=$work/turns MEASURE_ROUNDS=$rounds; mkdir -p "$MEASURE_DIR"
for side in ours main; do
  root=${!side}; pkg=$root/packages/envoy/internal/dispatch/delivery
  printf '{"Replace":{"%s":"%s"}}' "$pkg/settle_cost_measure_test.go" "$(realpath "$test")" > "$work/$side.json"
  echo "building $side at $(git -C "$root" rev-parse HEAD 2>/dev/null || echo "$root")"
  go -C "$root/packages/envoy" test -c -vet=off -overlay "$work/$side.json" -o "$work/$side.test" ./internal/dispatch/delivery/ || { echo "the $side tree does not build"; exit 1; }
done
pids=()
for side in ours main; do
  (cd "${!side}/packages/envoy/internal/dispatch/delivery" && MEASURE_SIDE=$side "$work/$side.test" -test.run '^TestMeasureWhatAWriteOfAPullRequestCosts$' -test.v -test.count=1 -test.timeout=100m > "$work/$side.log" 2>&1) & pids+=($!)
done
status=0
wait "${pids[0]}" || status=$?; first=$status
[ "$first" = 0 ] || kill "${pids[1]}" 2>/dev/null
wait "${pids[1]}" || status=$?
for side in ours main; do echo "== $side"; grep -E '^(--- |ok|FAIL|PASS|panic)|_test.go:[0-9]+: ' "$work/$side.log" | grep -v 'storetest: ' | tail -15; done
python3 - "$MEASURE_DIR" <<'PY'
import json,sys,os,statistics as st
d=sys.argv[1]; rows=[]
for s in ('main','ours'):
    p=f'{d}/{s}.jsonl'; rows+=[json.loads(l) for l in open(p)] if os.path.exists(p) else []
def q(v,p): v=sorted(v); return v[min(len(v)-1,int(p*len(v)+0.999999)-1)]
print(f"{'write':44s} {'use':3s} {'side':5s} {'n':>3s} | transaction ms: median    p95     max | handler ms: median    p95     max | statements  CopyKeys  connections")
bad=[]
for w in sorted({r['Write'] for r in rows}):
    for u in (1,2):
        med={}
        for s in ('main','ours'):
            g=[r for r in rows if (r['Write'],r['Use'],r['Side'])==(w,u,s)]
            if not g: continue
            t=[r['TransactionMs'] for r in g]; h=[r['HandlerMs'] for r in g]; med[s]=st.median(h)
            print(f"{w:44s} {u:<3d} {s:5s} {len(g):3d} | {st.median(t):22.1f} {q(t,.95):7.1f} {max(t):7.1f} | {st.median(h):18.1f} {q(h,.95):7.1f} {max(h):7.1f} | {st.median([r['Statements'] for r in g]):10.0f} {max(r['CopyKeys'] for r in g):9d} {max(r['Connections'] for r in g):12d}")
            if s=='ours' and max(h)>(2000 if u==1 else 500): bad.append(f"{w}, use {u}: the largest is {max(h):.0f} ms, above {2000 if u==1 else 500}")
        if len(med)==2:
            print(f"{'':44s} ours less main, median: {med['ours']-med['main']:.1f} ms")
            if u==2 and w[0] in '23' and med['ours']-med['main']>50: bad.append(f"{w}, use 2: {med['ours']-med['main']:.0f} ms more than main at the median, above 50")
print('LIMITS '+('held' if rows and not bad else 'not held: '+'; '.join(bad or ['no numbers'])))
PY
[ -z "${MEASURE_OUT:-}" ] || { mkdir -p "$MEASURE_OUT" && cp "$MEASURE_DIR"/*.jsonl "$work"/*.log "$MEASURE_OUT"/; }
exit "$status"
