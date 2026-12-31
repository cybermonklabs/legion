import json,sys,collections
def load(p): return {(l['version'],l['kind'],l['operation'],l['send'] if 'keys kept' not in l['kind'] else 0):l for l in map(json.loads,open(p))}
a,b=load('without.jsonl'),load('with.jsonl'); assert a.keys()==b.keys()
FENCE={'STALE_EPOCH','EPOCH_NOT_RAISED','EPOCH_INPUT'}; n=collections.Counter(); bad=[]; ops=collections.defaultdict(set)
for k in a:
    x,y=a[k],b[k]
    if 'keys kept' in k[1]:
        if x['send']!=y['send']: bad.append((k,'keys kept'))
        continue
    p,q=x['body'],y['body']
    if x['status']<400: continue
    fence=p['code'] in FENCE; n[(k[0],'fence' if fence else 'other','problem' if 'problem' in y['type'] else 'plain')]+=1
    if fence: ops[(k[0],p['code'])].add(k[2])
    if x['status']!=y['status'] or x['retry']!=y['retry'] or x['replayed']!=y['replayed']: bad.append((k,'status or header'))
    for m in p:
        if p[m]!=q.get(m): bad.append((k,m))
    new=set(q)-set(p); want={'type','title','status','detail'} if 'problem' in y['type'] else set()
    if new!=want: bad.append((k,'new members',new))
    if want and (q['detail']!=q['error'] or q['status']!=y['status']): bad.append((k,'detail'))
print('refusals compared',dict(n)); print('faults',len(bad),bad[:5]); print({k:len(v) for k,v in ops.items()})
