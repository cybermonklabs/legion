import collections
from concurrent.futures import ThreadPoolExecutor as T
exec(open('/legion/scratch/tmp/i10462/f/board/n/steps_cmp.py').read().split("W='from")[0])
items=json.load(open('/legion/scratch/tmp/i10462/f/board/n/nov_phase.json'))
by=collections.defaultdict(list)
for i in items: by[i['issue']].append((i['observed_at'],i['value']))
act=('implementing','testing','reviewing','accepting','retro','merging','planning','admitted')
live=[k for k,v in by.items() if v[0][0]<'2026-11-21T11' and v[0][1] in act]
early=[k for k,v in by.items() if len(v)>=3 and v[0][0]<'2026-11-21T20' and k not in live]
old=[k for k,v in by.items() if v[0][0]<'2026-11-21T11' and v[0][1]=='done' and len(v)==1]
import random; random.seed(3)
def steps(k):
    s=D(f'/api/v2/issues/{k}/steps?limit=200'); g=s.get('items',[])
    return k,s.get('total'),min((x.get('started_at') or x.get('ended_at') or '9' for x in g),default=None)
for name,ks in (('at work at the first observation',live[:45]),('moved on 21 November',early[:45]),('done before the first observation',random.sample(old,25))):
    with T(4) as t: r=list(t.map(steps,ks))
    have=[x for x in r if x[1]]
    print(name,len(ks),'asked,',len(have),'have steps, no answer',sum(x[1] is None for x in r),'; earliest starts',sorted((x[2],x[0]) for x in have)[:4])
    print('  without steps:',[ (x[0],by[x[0]][-1][0][:16],by[x[0]][-1][1]) for x in r if x[1]==0][:12])
