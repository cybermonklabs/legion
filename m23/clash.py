import subprocess,re
G='/legion/repos/github.com/cybermonklabs/legion'; B='ed1e51c4ebf423f6ce3f1c486f0706ac49ff6424'
g=lambda *a: subprocess.run(['git','-C',G,*a],capture_output=True,text=True,check=True).stdout
M='packages/envoy/internal/dispatch/store/migrations'
def side(r):
    fs=[f for f in g('diff','--name-only','--diff-filter=AM',B,r,'--',M).split()]
    o={}
    for f in fs:
        s=re.sub(r'--[^\n]*','',g('show',f'{r}:{f}').lower())
        names=set()
        for m in re.finditer(r'(create or replace|create|drop|alter)\s+(?:constraint\s+)?(function|trigger|view|table|policy|index)\s+(?:concurrently\s+)?(?:if (?:not )?exists\s+)?(?:only\s+)?(?:public\.)?("?[a-z_0-9]+)',s): names.add((m[2],m[3]))
        for m in re.finditer(r'\bon\s+(?:public\.)?([a-z_0-9]+)\b',s): names.add(('on',m[1]))
        words=set(re.findall(r'[a-z_][a-z_0-9]{5,}',s))
        o[f.split('/')[-1]]=(names,words)
    return o
mine,theirs=side('refs/impl8/cand'),side('refs/impl8/train')
mn=set().union(*(v[0] for v in mine.values())); tables={x for x in set().union(*(v[1] for v in mine.values())) if x.endswith('_owed') or 'seed_cursor' in x}
funcs={n for k,n in mn if k in('function','trigger')}
print('my functions and triggers:',sorted(funcs)); print('my queues:',sorted(tables))
for f,(n,w) in sorted(theirs.items()):
    c=sorted({x for k,x in n if k in('function','trigger','view')}&funcs); q=sorted(w&tables); u=sorted(w&funcs-set(c))
    if c or q or u: print(f,'| writes again',c,'| names queue',q,'| uses',u)
