import os,subprocess
b='/legion/scratch/tmp/impl/judge-prog/'
def src(p):
    q=b+'b5/'+p
    return open(q if os.path.exists(q) else b+'b5src/'+p).read()
def put(p,s):
    q=b+'b5/'+p; os.makedirs(os.path.dirname(q),exist_ok=True); open(q,'w').write(s)
def sub(p,*pairs):
    s=src(p)
    for a,c in pairs: assert s.count(a)==1,(p,a,s.count(a)); s=s.replace(a,c)
    put(p,s)
