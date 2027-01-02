import json,sys,collections
L=sys.argv[1]; J=lambda f: json.load(open(f))
def rows(f): d=J(f); return {r['key']:r for r in (d.values() if isinstance(d,dict) else d)}
n=rows(f'l12-{L}-390.json'); o=rows('l12-b-wk-390.json'); both=set(n)&set(o)
print('390 heights',collections.Counter(r['h'] for r in n.values()),'rows in both',len(both),'another height',sum(n[k]['h']!=o[k]['h'] for k in both),'another end of line',sum((n[k]['goesOn'],n[k]['secondWidth'],n[k]['cut'])!=(o[k]['goesOn'],o[k]['secondWidth'],o[k]['cut']) for k in both))
print('1440 heights',collections.Counter(r['h'] for r in rows(f'l12-{L}-1440.json').values()),'over',sum(bool(r['over']) for r in rows(f'l12-{L}-1440.json').values()),'before',collections.Counter(r['h'] for r in rows('l12-next-wk-d-1440.json').values()))
e=rows(f'edges-{L}-webkit-390.json'); p=rows('edges-final-webkit-390.json'); b=set(e)&set(p); print('edges rows in both',len(b),'different',sum(any(e[k][f]!=p[k][f] for f in ('above','onKey','below','tall','beyond')) for k in b))
def flat(r): return r['fine']+r['coarse']
g=rows(f'l24-{L}-webkit-390.json')
for name in ('end','c'):
    q=rows(f'l24-{name}-webkit-390.json'); b=set(g)&set(q); moved=collections.Counter(x+y for k in b for s,t in zip(flat(q[k]),flat(g[k])) for x,y in zip(s,t) if x!=y)
    print('press area against',name,'rows in both',len(b),'of',len(g),'points that changed hands (before, now)',dict(moved))
m=rows('l24-main-webkit-390.json'); b=set(g)&set(m); moved=collections.Counter(x+y for k in b for s,t in zip(flat(m[k]),flat(g[k])) for x,y in zip(s,t) if x!=y); print('against the old main (control, must differ) rows',len(b),dict(moved))
