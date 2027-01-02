import os,shutil
R='/legion/scratch/tmp/impl/judge-prog/'
T=R+os.environ.get('TREE','tree')+'/'
def take(p):
    if not os.path.exists(T+p):
        os.makedirs(os.path.dirname(T+p),exist_ok=True); shutil.copy(next(d+p for d in (R+'frame/',R+'base/',R+'main/') if os.path.exists(d+p)),T+p)
    return open(T+p).read()
def put(p,s):
    os.makedirs(os.path.dirname(T+p),exist_ok=True); open(T+p,'w').write(s)
def edit(p,*pairs):
    s=take(p)
    for a,b in pairs:
        assert s.count(a)==1,(p,s.count(a),a); s=s.replace(a,b)
    put(p,s)
