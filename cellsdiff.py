import json,sys,collections
a,b=[json.load(open(p)) for p in sys.argv[1:3]]
for k in ('box','head','pager','page'): 
    if a[k]!=b[k]: print(f'  {k}: chromium {a[k]} webkit {b[k]}')
ca,cb=dict(a['cols']),dict(b['cols'])
print('  column widths off by over 2 px:',{k:(ca[k],cb.get(k)) for k in ca if abs(ca[k]-(cb.get(k) or 0))>2})
B={r['key']:r for r in b['rows']}; out=collections.defaultdict(list)
for r in a['rows']:
    o=B.get(r['key'])
    if not o: out['row missing'].append(r['key']); continue
    if abs(o['h']-r['h'])>0.6: out['row height'].append(f"{r['key']} {r['h']}->{o['h']}")
    for c,x in r['cells'].items():
        y=o['cells'].get(c,{'lines':[],'hidden':'?'})
        if x['hidden']!=y['hidden']: out[f'{c}: text that only one engine hides'].append(f"{r['key']} [{x['hidden']}]->[{y['hidden']}]")
        if len(x['lines'])!=len(y['lines']): out[f'{c}: number of lines'].append(f"{r['key']} {x['lines']}->{y['lines']}")
        elif any(abs(p-q)>2 for p,q in zip(x['lines'],y['lines'])): out[f'{c}: place over 2 px'].append(f"{r['key']} {x['lines']}->{y['lines']}")
for k,v in out.items(): print(f'  {k}: {len(v)} of {len(a["rows"])} rows, such as {"; ".join(v[:3])}'[:420])
