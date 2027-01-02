import json,re,sys
def load(f):
    d={}
    for l in open(f):
        m=re.match(r'@@ (\w+) (\d+) ([^:]+): (.*)',l)
        if m: d[(m[2],m[3])]=m[4].strip()
    return d
a,b=load(sys.argv[1]),load(sys.argv[2]); same=0
for k in [*a,*[k for k in b if k not in a]]:
    x,y=a.get(k),b.get(k)
    if x==y: same+=1; continue
    try: p,q=json.loads(x),json.loads(y); print(*k,{f:(p.get(f),q.get(f)) for f in {**p,**q} if p.get(f)!=q.get(f)})
    except Exception: print(*k,'|',x,'|',y)
print('acts',len(a),len(b),'the same',same)
