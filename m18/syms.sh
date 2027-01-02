cd /legion/scratch/tmp/m18; G=/legion/repos/github.com/cybermonklabs/legion; M=$(cat main); O=$(cat ours); N=$(cat newtree)
rm -rf pk; mkdir -p pk/new pk/old
P=packages/envoy/internal/dispatch
git -C $G archive $N $P/docs $P/refs $P/store packages/envoy/cmd/dispatch | tar -x -C pk/new --wildcards '*.go'
git -C $G archive $M $P/docs $P/refs $P/store packages/envoy/cmd/dispatch | tar -x -C pk/old --wildcards '*.go'
cat > syms.py <<'Q'
import re,pathlib,sys
B=pathlib.Path('/legion/scratch/tmp/m18/pk')
def decl(t):
    names=set(re.findall(r'^(?:func|type|const|var) ([A-Za-z_]\w*)',t,re.M))
    for b in re.findall(r'^(?:const|var|type) \(\n(.*?)^\)',t,re.S|re.M):
        for l in re.findall(r'^\t([A-Za-z_]\w*(?:, *[A-Za-z_]\w*)*)(?: |$)',b,re.M): names|=set(re.split(r', *',l))
    return names
def strip(t): return re.sub(r'`[^`]*`|"(?:\\.|[^"\\\n])*"|//[^\n]*','',t)
for pkg in ('packages/envoy/internal/dispatch/docs','packages/envoy/internal/dispatch/refs','packages/envoy/internal/dispatch/store','packages/envoy/cmd/dispatch'):
    def rd(r): return {f.name:f.read_text() for f in (B/r/pkg).glob('*.go')}
    new,old=rd('new'),rd('old')
    dn=[(f,n) for f,t in new.items() for n in decl(t)]
    have={n for _,n in dn}; lost=set().union(*(decl(t) for t in old.values()))-have
    for f,t in new.items():
        s=strip(t)
        for n in lost:
            if re.search(r'(?<![\w.])'+n+r'\b(?!\s*:[^=])',s): print(pkg.split('/')[-1],f,'LOST',n)
    from collections import Counter
    pk=Counter(n for _,n in dn if n not in('init','_','main','TestMain'))
    for n,c in pk.items():
        if c>1: print(pkg.split('/')[-1],'TWICE?',n,[f for f,m in dn if m==n])
    print(pkg,len(new),'files',len(lost),'lost names')
Q
python3 -I syms.py
