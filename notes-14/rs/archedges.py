import os,re,sys
d=sys.argv[1]+"/.dispatch/architecture"; notes={}
for f in os.listdir(d):
    s=open(os.path.join(d,f)).read().split("---",2)
    if len(s)<3: continue
    fm=s[1]
    m=re.search(r"^paths:\s*\[(.*?)\]",fm,re.M|re.S)
    paths=[p.strip().strip("\"'") for p in m.group(1).split(",")] if m else re.findall(r"^  - (\S+)",fm[fm.find("paths:"):],re.M)
    edges=dict(re.findall(r"^  ([a-z0-9-]+): (build|runtime)",fm,re.M))
    notes[f[:-3]]=(paths,edges)
own={}
for line in open(sys.argv[1]+"/importers"):
    p=line.strip(); best=("",None)
    for n,(paths,_) in notes.items():
        for q in paths:
            if (p==q or p.startswith(q.rstrip("/")+"/")) and len(q)>len(best[0]): best=(q,n)
    own.setdefault(best[1],[]).append(p)
for n,fs in sorted(own.items(),key=lambda x:str(x[0])):
    if n=="dispatch-doctext": continue
    e=notes[n][1].get("dispatch-doctext") if n else None
    code=[f for f in fs if not f.endswith("_test.go")]
    print("has " if e else "MISS",n,len(code),"code",len(fs)-len(code),"tests",(code or fs)[0][-60:])
