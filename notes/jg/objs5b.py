import subprocess,re,sys
G='--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git'
H='d6c56eef3aaf2b85935287fc4b08e96505b4cd03';B='5e07117fdeb6fa3aa6fe575d12889b1d29f92ed8';M='packages/envoy/internal/dispatch/store/migrations'
def files(rev):
    names=[n for n in subprocess.run(['git',G,'diff','--diff-filter=A','--name-only',B,rev,'--',M],capture_output=True,text=True).stdout.split() if n.endswith('.up.sql')]
    out=subprocess.run(['git',G,'cat-file','--batch'],input=''.join(f'{rev}:{n}\n' for n in names).encode(),capture_output=True).stdout
    res={};p=0
    for n in names:
        e=out.index(b'\n',p);size=int(out[p:e].split()[2]);res[n.split('/')[-1]]=out[e+1:e+1+size].decode();p=e+2+size
    return res
pat=re.compile(r'\b(create(?:\s+or\s+replace)?|drop|alter)\s+(?:unique\s+)?(function|trigger|view|table|index|policy|constraint)\s+(?:concurrently\s+)?(?:if\s+(?:not\s+)?exists\s+)?(?:only\s+)?(?:public\.)?([a-z_0-9]+)(?:\s+on\s+(?:public\.)?([a-z_0-9]+))?',re.I)
def objs(s): return {(k.lower(),n.lower()) for _,k,n,_ in pat.findall(s)}
o=files(H);g=files('refs/impl7/group5b')
ours=set().union(*[objs(s) for s in o.values()])
print('ours',len(ours),sorted(ours))
for n,s in g.items():
    both=objs(s)&ours
    if both: print('BOTH',n,sorted(both))
allg=' '.join(g.values())
names={n for _,n in ours}
for n in sorted(names):
    hit=[f for f,s in g.items() if re.search(r'\b'+n+r'\b',s)]
    if hit: print('named',n,hit)
words=set(re.findall(r'[a-z_0-9]{8,}',' '.join(o.values())))
print('functions of the group that our files name:',sorted({n for s in g.values() for k,n in objs(s) if k in('function','view','trigger') and n in words}))
