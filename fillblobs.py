# fillblobs.py COMMIT [NOT...]: brings into small.git, from the full clone, each blob that `git log -p --remerge-diff COMMIT --not NOT...` reads.
import os,subprocess,sys
Q='/legion/scratch/tmp/t9024/small.git'; W='/legion/workspaces/cybermonklabs/legion/infra-9024'
env={**os.environ,'GIT_NO_LAZY_FETCH':'1'}
def g(r,*a,i=None,raw=False):
    p=subprocess.run(['git','-C',r,*a],input=i,capture_output=True,env=env)
    if p.returncode and not raw: sys.exit('%s: %s'%(' '.join(a)[:120],p.stderr.decode(errors='replace')[-300:]))
    return p.stdout if raw else p.stdout.decode()
C=sys.argv[1]; N=sys.argv[2:] or ['refs/remotes/origin/main']
def raw(*a):
    o={}
    for l in g(Q,'diff-tree','-r','--no-renames','--no-commit-id','--raw','--no-abbrev',*a).splitlines():
        if l.startswith(':'):
            f=l[1:].split('\t'); m=f[0].split(); o[f[1]]=[x for x,mode in ((m[2],m[0]),(m[3],m[1])) if set(x)!={'0'} and mode!='160000']
    return o
need=set(); commits=g(Q,'rev-list','--parents',C,'--not',*N).split('\n')
for l in filter(None,commits):
    c,*ps=l.split()
    if len(ps)<2:
        for ids in raw('--root',c).values(): need.update(ids)
        continue
    base=g(Q,'merge-base',*ps).strip(); one,two=raw(base,ps[0]),raw(base,ps[1])
    for p in set(one)&set(two): need.update(one[p]+two[p])
    for p in ps:
        for path,ids in raw(p,c).items():
            if path in one and path in two or path not in one and path not in two: need.update(ids)
def lacks(r,ids): return [l.split()[0] for l in g(r,'cat-file','--batch-check',i=('\n'.join(ids)+'\n').encode()).splitlines() if l.endswith(' missing')]
miss=lacks(Q,sorted(need)); print(len([c for c in commits if c]),'commits read',len(need),'blobs;',len(miss),'missing here')
if miss:
    gone=lacks(W,miss); print(len(gone),'of them missing in the full clone too',gone[:3])
    pack=g(W,'pack-objects','--stdout','-q',i=('\n'.join(x for x in miss if x not in set(gone))+'\n').encode(),raw=True)
    p=subprocess.run(['git','-C',Q,'index-pack','--stdin'],input=pack,capture_output=True); print('index-pack',p.returncode,p.stderr.decode()[-200:]); print('still missing',len(lacks(Q,sorted(need))))
