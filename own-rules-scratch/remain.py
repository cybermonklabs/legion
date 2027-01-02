import sys,collections,re,io,contextlib
which=sys.argv[1:] 
buf=io.StringIO()
with contextlib.redirect_stdout(buf):
    exec(open('decide.py').read().split("if __name__=='__main__'")[0])
OLDKEEP=set(keep)
src=open('classify.py').read().split("if __name__")[0]
sys.argv=['x','.','uses-now.json']
with contextlib.redirect_stdout(buf):
    exec(src)
byfile={}
for r in rows:
    if len(r)==5: byfile.setdefault(r[1],collections.Counter())[r[0]]+=1
for n in prod:
    if n not in dest:
        c=byfile.get(prod[n]['file']); dest[n]=(c.most_common(1)[0][0]+'?') if c else 'new?'
# per test: goes functions and the test declaration which calls them
T={d['name']:d for d in U if d['test']}
def reachT(n):
    s=set(); st=[n]
    while st:
        x=st.pop()
        if x in s: continue
        s.add(x)
        for d in test.get(x,[]):
            st+=[u for u in d['uses'] or [] if u in test]
    return s
out=collections.defaultdict(list)
for n in sorted(OLDKEEP):
    if n not in test: print('gone',n); continue
    for h in reachT(n):
        for d in test.get(h,[]):
            g={u for u in d['uses'] or [] if u in prod and prod[u]['kind']=='func' and dest[u].startswith('goes')}
            if g: out[(d['file'],h)].append((n,tuple(sorted(g))))
for (f,h),l in sorted(out.items()):
    if which and not any(w in f for w in which): continue
    gs=sorted(set().union(*[set(g) for _,g in l]))
    print(f,h,len(l),' '.join(gs),'' if len(l)>2 else [n for n,_ in l if n!=h])
