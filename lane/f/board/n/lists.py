"""lists.py: for the three list files, rows of api/tests/{delivery,legion,conversations,checks,rest,projects,issues,access,routes} and legion packages whose test function is gone: rename or drop; sorts as the file was."""
import sys,re,json,glob,os
sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,W
REN=dict(a.split('=') for a in sys.argv[1:] if '=' in a)
def funcs(pkg):
    out=set()
    for f in glob.glob(W+'/'+pkg+'/*_test.go'): out|=set(re.findall(r'(?m)^func (Test\w+|Fuzz\w+|Benchmark\w+)\(',open(f).read()))
    return out
cache={}
def have(pkg,n):
    if pkg not in cache: cache[pkg]=funcs(pkg)
    return n in cache[pkg]
CONF=re.compile(r'<<<<<<< [^\n]*\n(.*?)\|\|\|\|\|\|\| [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def merge(s):
    def f(m):
        o=m.group(1).splitlines(True); t=m.group(3).splitlines(True); b=m.group(2).splitlines(True)
        return ''.join(o+[l for l in t if l not in o and l not in b])
    return CONF.sub(f,s)
def fix(p,pkgof,central):
    s=rd(p); s=merge(s); L=s.split('\n'); head,rows=L[0],[l for l in L[1:] if l]
    out=[];seen=set()
    for l in rows:
        c=l.split('\t'); pkg=pkgof(c)
        k=next((i for i,x in enumerate(c) if x.startswith('["')),None)
        if pkg is None or k is None or not glob.glob(W+'/'+pkg+'/*_test.go'): out.append(l); continue
        t=json.loads(c[k])[0]
        if not t.startswith('Test') or have(pkg,t):
            if l not in seen: out.append(l)
            seen.add(l); continue
        if t in REN and have(pkg,REN[t]):
            c[k]=json.dumps([REN[t]],separators=(',',':'))
            if central: c[4]=json.dumps([c[0],c[1],[t]],separators=(',',':'))
            n='\t'.join(c)
            if n not in seen: out.append(n); print('ren',t,'->',REN[t])
            seen.add(n); continue
        print('drop',pkg.split('/')[-1],t)
    if central:
        out.sort() if rows==sorted(rows) else None
    out2=sorted(out)
    wr(p,'\n'.join([head]+out2)+'\n'); print(p,len(rows),'->',len(out2),'was sorted',rows==sorted(rows))
def central(c):
    m=re.match(r'//(packages/envoy/internal/dispatch/(?:api/tests/\w+|legion[\w/]*)):',c[0]); return m and m.group(1)
fix('bazel/test-case-exceptions.tsv',central,True)
for p in glob.glob(W+'/bazel/casecap/fragments/packages/envoy/internal/dispatch/api/tests/*/*.tsv')+glob.glob(W+'/bazel/casecap/fragments/packages/envoy/internal/dispatch/legion/**/*.tsv',recursive=True):
    q=p[len(W):].lstrip('/'); pkg=os.path.dirname(q[len('bazel/casecap/fragments/'):]); fix(q,lambda c,pkg=pkg:pkg,False)
