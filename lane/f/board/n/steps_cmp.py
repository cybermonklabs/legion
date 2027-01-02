import json,subprocess,collections
R='/legion/scratch/tmp/i10462/c-onmain/packages/envoy-client/bin/dispatch.ts'
def D(p):
    r=subprocess.run(['bun',R,'api','--path',p],capture_output=True,text=True,timeout=60)
    return json.loads(r.stdout) if r.returncode==0 else {'error':(r.stdout+r.stderr)[:200]}
W='from=2026-11-21T00:00:00Z&to=2026-12-01T00:00:00Z'
items=[];off=0
while True:
    p=D(f'/api/v2/projects/INFRA/legion/observations?{W}&field=phase&limit=1000&offset={off}')
    items+=p['items']; off+=1000
    if off>=p['total'] or off>=12000: break
print('phase rows in November',len(items),collections.Counter(json.dumps(i['value']) for i in items).most_common(20))
last={}
for i in items: last[i['issue']]=i
json.dump(items,open('/legion/scratch/tmp/i10462/f/board/n/nov_phase.json','w'))
done=[k for k,i in last.items() if i['value'] in ('done','closed','retro','merged',None)]
print(len(last),'issues;',len(done),'ended by their last phase'); print(done[:40])
