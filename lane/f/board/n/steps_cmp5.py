import collections
from concurrent.futures import ThreadPoolExecutor as T
exec(open('/legion/scratch/tmp/i10462/f/board/n/steps_cmp.py').read().split("W='from")[0])
items=json.load(open('/legion/scratch/tmp/i10462/f/board/n/nov_phase.json'))
by=collections.defaultdict(list)
for i in items: by[i['issue']].append((i['observed_at'],i['value']))
print('range',min(i['observed_at'] for i in items),max(i['observed_at'] for i in items),len(by))
act=('implementing','testing','reviewing','accepting')
w=[k for k,v in by.items() if any(b in act for _,b in v)]
def n(k): 
    a=D(f'/api/v2/issues/{k}/steps?limit=1'); return k,a.get('total',len(a.get('items',[])))
with T(6) as t: r=dict(t.map(n,w))
none=[k for k in w if not r[k]]
print(len(w),'issues with a working phase;',len(none),'without steps')
for k in sorted(none,key=lambda k:by[k][-1][0]): print(k,by[k][0][0][:16],by[k][0][1],'->',by[k][-1][0][:16],by[k][-1][1],len(by[k]))
