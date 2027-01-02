import re,glob,os
D='/legion/scratch/tmp/m23/'
def side(s):
    o={}
    for p in sorted(glob.glob(D+s+'/*.sql')):
        t=re.sub(r'--[^\n]*','',open(p).read().lower()); n=set()
        for m in re.finditer(r'(create or replace|create|drop|alter)\s+(?:constraint\s+)?(function|trigger|view|table|policy)\s+(?:if (?:not )?exists\s+)?(?:only\s+)?(?:public\.)?"?([a-z_0-9]+)',t): n.add((m[1],m[2],m[3]))
        o[os.path.basename(p)]=(n,set(re.findall(r'[a-z_][a-z_0-9]{5,}',t)),t)
    return o
a,b=side('cand'),side('train')
fn={x for n,_,_ in a.values() for v,k,x in n if k in('function','trigger')}
tb={x for _,w,_ in a.values() for x in w if x.endswith('_owed') or 'seed_cursor' in x}
print('mine write:',sorted(fn)); print('my queues:',sorted(tb))
for f,(n,w,t) in b.items():
    c=sorted({(v,x) for v,k,x in n if k in('function','trigger','view')  and x in fn}); q=sorted(w&tb); u=sorted((w&fn)-{x for _,x in c})
    if c or q or u: print('*',f,'| writes again',c,'| queues',q,'| uses',u)
print('the group drops:',sorted({(k,x) for n,_,_ in b.values() for v,k,x in n if v=='drop'}))
