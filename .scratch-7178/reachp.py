import subprocess,os,re,collections,sys
import xml.etree.ElementTree as E
A,C='67706fc1','5d299746'; w=os.environ['TMPDIR']+'/w/'
sh=lambda *a: subprocess.run(a,capture_output=True,text=True)
show=lambda c,f: sh('git','show',c+':'+f).stdout
fs=[l.split('\t') for l in sh('git','diff','--name-status','--no-renames',A,C).stdout.splitlines()]
fs=[(s,f) for s,f in fs if not f.endswith(('go_sleeps.txt','.tsv','.md')) and '/.changes/' not in f]
def pkg(f):
    d=os.path.dirname(f)
    while d and not os.path.exists(os.path.join(d,'BUILD.bazel')): d=os.path.dirname(d)
    return d
def rules(t):
    r={}
    for m in re.finditer(r'^(\w+)\(\n(.*?)^\)',t,re.S|re.M):
        n=re.search(r'^    name = "([^"]+)"',m.group(2),re.M)
        if n: r[n.group(1)]=m.group(0)
    return r
def strip(l):
    s=l[1:].strip()
    return '' if s.startswith(('//','/*','*')) else re.sub(r'\s*//.*$','',s)
code,comm=set(),set(); gone=[]
for s,f in fs:
    d=pkg(f)
    if f.endswith('BUILD.bazel'):
        a,b=rules(show(A,f)),rules(show(C,f)); ch=[n for n in b if a.get(n)!=b[n]]
        for n in ch: code.add('//%s:%s'%(d,n))
        continue
    if s=='D': gone.append(f); continue
    l='//%s:%s'%(d,os.path.relpath(f,d) if d else f)
    only=False
    if f.endswith('.go') and s=='M':
        x=sh('git','diff','-U0',A,C,'--',f).stdout.splitlines()
        m=collections.Counter(strip(y) for y in x if y[:1]=='-' and y[:3]!='---'); p=collections.Counter(strip(y) for y in x if y[:1]=='+' and y[:3]!='+++')
        m.pop('',None);p.pop('',None); only=m==p
    (comm if only else code).add(l)
print('code labels',len(code),'comment-only files',len(comm),'deleted files',len(gone))
B=['nice','-n','5','bazel','--output_user_root='+os.environ['TMPDIR']+'/bazel','--host_jvm_args=-Xmx3g','query','--keep_going','--color=no','--curses=no','--output=xml']
U='//packages/envoy/... + //packages/contracts/... + //bazel/... + //packages/daemon/... + //docs/...'
def reach(ls):
    open(w+'q','w').write('let u = %s in tests(rdeps($u, set(%s)))'%(U,' '.join(sorted(ls))))
    r=subprocess.run(B+['--query_file='+w+'q'],capture_output=True,text=True)
    for e in sorted({l[:200] for l in r.stderr.splitlines() if 'ERROR' in l})[:4]: print(e)
    out={}
    for x in E.fromstring(r.stdout).findall('rule'):
        a={c.get('name'):c for c in x}; v=lambda k: a[k].get('value') if k in a else ''
        out[x.get('name')]=(v('size'),[t.get('value') for t in a['tags']] if 'tags' in a else [],x.get('class'))
    return out
rc=reach(code); rm=reach(comm)
big=lambda r:{n for n,z in r.items() if z[0]!='small' and z[2]!='test_suite' and 'manual' not in z[1]}
bc,bm=big(rc),big(rm)
print('reached by code: %d tests, larger %d'%(len(rc),len(bc))); print('only by comments, larger:',len(bm-bc))
print(collections.Counter(n.split(':')[0].replace('//packages/','') for n in bc).most_common(30))
open(w+'big97c.txt','w').write('\n'.join(sorted(bc))+'\n'); open(w+'code97.txt','w').write('\n'.join(sorted(code))+'\n')
print(sorted(l for l in code if '_test' not in l)[:60])
