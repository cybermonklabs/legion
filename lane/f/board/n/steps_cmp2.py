import json,collections,random
exec(open('/legion/scratch/tmp/i10462/f/board/n/steps_cmp.py').read().split("W='from")[0])
items=json.load(open('/legion/scratch/tmp/i10462/f/board/n/nov_phase.json'))
by=collections.defaultdict(list)
for i in items: by[i['issue']].append((i['observed_at'],i['value']))
moved={k:v for k,v in by.items() if len(v)>=6 and v[-1][1]=='done' and v[0][0]>'2026-11-21T11'}
print(len(moved),'issues went through several phases and ended in November; last day read',items[-1]['observed_at'])
random.seed(7); pick=sorted(random.sample(sorted(moved),14),key=lambda k:moved[k][-1][0])
for k in pick:
    s=D(f'/api/v2/issues/{k}/steps?limit=200'); g=s.get('items',[])
    st=sorted(x.get('started_at') or '' for x in g)
    o=D(f'/api/v2/projects/INFRA/legion/observations?from=2026-11-21T00:00:00Z&to=2027-01-02T00:00:00Z&issue={k}&limit=1')
    i=D(f'/api/v1/issues/{k}')
    print(k,'phases',len(moved[k]),moved[k][0][0][:16],'->',moved[k][-1][0][:16],'| observations',o.get('total'),'| steps',s.get('total',s),st[:1],'| status',i.get('status'),str(i.get('closed_at') or i.get('done_at'))[:16])
