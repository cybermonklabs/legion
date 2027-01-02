import json,re,collections
L=open('plan59.md').read().split('\n')
# sections: a task block start or a heading naming a task
sec=[];cur='intro'
for l in L:
    m=re.match(r':::plan_task\{#([a-z0-9-]+)',l)
    h=re.match(r'#{2,5} .*?`([a-z0-9-]+)`',l) 
    if m: cur=m[1]
    elif h: cur=h[1]
    elif re.match(r'## ',l): cur='H:'+l[3:40]
    sec.append(cur)
def where(w):
    r=collections.Counter()
    for l,s in zip(L,sec):
        if re.search(r'(?<![\w.])'+re.escape(w)+r'(?!\w)',l): r[s]+=1
    return r
P=[x for x in json.load(open('prodcallers.json'))]
out=[]
for x in P:
    fs={f:v for f,v in x['files'].items() if f.startswith('packages/')}
    if not fs: continue
    if x['name'].startswith(('Test','Benchmark','Fuzz')): continue
    out.append((x['name'],x['kind'],x['dest'],fs))
print(len(out),'names',sum(len(o[3]) for o in out),'rows')
files=collections.Counter(f for o in out for f in o[3])
json.dump(out,open('rows.json','w'))
for f,n in sorted(files.items()):
    b=f.split('/')[-1]
    print(n,f.replace('packages/envoy/','').replace('internal/dispatch/',''),'|',dict(where('/'.join(f.split('/')[-2:]))+collections.Counter()) or dict(where(b)))
