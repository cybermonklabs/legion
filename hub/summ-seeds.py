import sys, json, glob, os, collections
R = sys.argv[1]
for f in sorted(glob.glob(R + '/harness/seed*.jsonl')) + sorted(glob.glob(R + '/mainmain/seed*.jsonl')):
    recs = [json.loads(l) for l in open(f)]
    bad = [r for r in recs if r.get('unexplained')]
    named = collections.Counter(x.get('outcome') for r in recs for x in (r.get('named') or []))
    print(f"{os.path.relpath(f, R)}: {len(recs)} records, {len({r['index'] for r in recs})} distinct, {len(bad)} with unexplained ({sum(len(r['unexplained']) for r in bad)} entries), named {dict(named)}, refused {sum(len(r.get('refused') or []) for r in recs)}")
    for r in bad:
        fields = sorted({(u['at'], u['event'], u['field']) for u in r['unexplained']})
        print(f"   #{r['index']}: {r['name'][:200]}\n      first: {json.dumps(r['unexplained'][0])[:380]}")
