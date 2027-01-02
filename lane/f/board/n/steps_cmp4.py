import collections
from concurrent.futures import ThreadPoolExecutor as T
exec(open('/legion/scratch/tmp/i10462/f/board/n/steps_cmp.py').read().split("W='from")[0])
items=json.load(open('/legion/scratch/tmp/i10462/f/board/n/nov_phase.json'))
by=collections.defaultdict(list)
for i in items: by[i['issue']].append((i['observed_at'],i['value']))
act=('implementing','testing','reviewing','accepting','retro','merging','planning')
live=[k for k,v in by.items() if v[0][0]<'2026-11-21T11' and v[0][1] in act]
def steps(k): return k,D(f'/api/v2/issues/{k}/steps?limit=200').get('items',[])
with T(4) as t: r=dict(t.map(steps,live))
print(len(live),'issues at work in a phase at the first observation;',sum(bool(v) for v in r.values()),'have steps')
c=collections.Counter((s.get('started_at') or 'none')[:13] for v in r.values() for s in v if (s.get('started_at') or '')<'2026-11-22')
print('starts by hour',sorted(c.items()))
print('same instant',collections.Counter(s.get('started_at') for v in r.values() for s in v).most_common(3))
for k in ('INFRA-5055','INFRA-5018'):
    print('==',k); s=steps(k)[1]
    for x in s: print('  step',x.get('kind'),x.get('role'),x.get('task'),(x.get('started_at')or'-')[:19],(x.get('ended_at')or'-')[:19],x.get('result'))
    print('  phases',[(a[:16],b) for a,b in by[k]])
    o=[];off=0
    while True:
        p=D(f'/api/v2/projects/INFRA/legion/observations?from=2026-11-21T00:00:00Z&to=2027-01-02T00:00:00Z&issue={k}&limit=1000&offset={off}'); o+=p['items']; off+=1000
        if off>=p['total']: break
    print('  observations by field',collections.Counter(i['field'] for i in o).most_common())
    print('  step keys',sorted(s[0]) if s else None)
