#!/usr/bin/env bash
# cmprun.sh <dir of p*.jsonl> : compares each part in its own process; a killed part runs again; finished parts are kept
set -u
D=$TMPDIR/disp; P=$1
for f in "$P"/p*.jsonl; do
  b=${f%.jsonl}; [ -s "$b.json" ] && continue
  for try in 1; do
    BUN_JSC_forceRAMSize=268435456 bun --smol "$D/compare.ts" "$D/frozen" "$f" "$b.report" > "$b.tmp" 2> "$b.err" && { mv "$b.tmp" "$b.json"; break; }

  done
  [ -s "$b.json" ] || echo "$b gave nothing: $(tail -1 "$b.err" | cut -c1-200)"
done
python3 -I - "$P" <<'PY'
import glob,json,sys,collections
t=collections.defaultdict(collections.Counter)
for f in glob.glob(sys.argv[1]+"/*.json"):
    for k,c in json.load(open(f)).items(): t[k].update(c)
for k,c in sorted(t.items()): print(k,dict(c))
PY
