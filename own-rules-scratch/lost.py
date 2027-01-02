import sys,collections,re,io,contextlib
sys.argv=['x','.','uses-now.json']
src=open('classify.py').read().split("if __name__")[0]
with contextlib.redirect_stdout(io.StringIO()): exec(src)
byfile={}
for r in rows:
    if len(r)==5: byfile.setdefault(r[1],collections.Counter())[r[0]]+=1
for n in prod:
    if n not in dest:
        c=byfile.get(prod[n]['file']); dest[n]=(c.most_common(1)[0][0]+'?') if c else 'new?'
fn=lambda n: prod[n]['kind']=='func'
tests=[d['name'] for d in U if d['test'] and re.match(r'Test[A-Z_0-9]',d['name']) and d['kind']=='func']
SPECIAL={'TestUpdateIsLinearInTheBlockCount'}
info={}
for n in tests:
    seen,direct=closure(n); by=collections.defaultdict(set)
    for u in direct:
        if fn(u): by[dest[u].rstrip('?')].add(u)
    info[n]=(by,seen)
calls={n:[u for u in (d['uses'] or []) if u in prod and prod[u]['kind']=='func'] for n,d in prod.items()}
def reach(ns):
    s=set(); st=list(ns)
    while st:
        n=st.pop()
        if n in s or dest[n].startswith('goes'): continue
        s.add(n); st+=calls.get(n,[])
    return s
if __name__=='__main__':
    keep=[n for n in tests if not info[n][0]['goes'] or n in SPECIAL]
    cov=reach([u for n in keep for k,v in info[n][0].items() if k!='goes' for u in v])
    allr=reach([u for n in tests for k,v in info[n][0].items() if k!='goes' for u in v])
    print(len(tests),len(keep),len(allr),len(cov))
    for n in sorted(allr-cov,key=lambda n:(dest[n],prod[n]['file'])):
        who=[t for t in tests if n in info[t][0].get(dest[n].rstrip('?'),())]
        print(dest[n],prod[n]['file'],n,'<-',' '.join(who[:4]),len(who))
