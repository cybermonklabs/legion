"""touched.py <worktree> <tree before> <tree of the piece> <out file>: for each test folder, the tests whose code, or a fixture they use, the piece changes. By name, so rather too many than too few."""
import collections,io,re,subprocess,sys,tarfile
w,b,c,out=sys.argv[1:5]; A='packages/envoy/internal/dispatch/api/'
def tree(commit,*paths):
    raw=subprocess.run(['git','-C',w,'archive',commit,*[A+p for p in paths]],capture_output=True,check=True).stdout
    t=tarfile.open(fileobj=io.BytesIO(raw)); return {m.name[len(A):]:t.extractfile(m).read().decode() for m in t if m.isfile() and m.name.endswith('.go')}
now,was=tree(c,'apitest','tests'),tree(b,'apitest','tests')
CUT=re.compile(r'(?m)^(?=(?:func|var|type|const)\b)')
def decls(files):
    res={}
    for f,t in files.items():
        for d in CUT.split(t)[1:]:
            d=re.sub(r'(?m)^//.*\n','',d).rstrip(); m=re.match(r'func \((?:\w+ )?\*?(\w+)[^)]*\) (\w+)',d)
            if m: ns=[(m[1],m[2])]
            else:
                m=re.match(r'func (\w+)',d)
                ns=[('',m[1])] if m else [('',n) for n in (re.findall(r'(?m)^\t(\w+)\b',d) if re.match(r'(var|const|type) \(',d) else re.findall(r'^(?:var|const|type) (\w+)',d))]
            for n in ns: res[(f,)+n]=d
    return res
old,new=decls(was),decls(now); d_of=lambda f:f.rsplit('/',1)[0]
mention=collections.defaultdict(set)
for k,d in new.items():
    for n in set(re.findall(r'\w+',d)): mention[n].add(k)
held={}
def carriers(t):
    """The names through which a function can come to a value of the type: the type, the types that hold it, and every function or method whose first line names one of them."""
    if t not in held:
        names={t}; types={t}; todo=[t]
        while todo:
            for q in mention[todo.pop()]:
                d=new[q]; head=d.split('\n',1)[0]
                if d.startswith('type'):
                    if q[2] not in types: types.add(q[2]); names.add(q[2]); todo.append(q[2])
                elif types & set(re.findall(r'\w+',head)): names.add(q[2])
        held[t]=names
    return held[t]
def users(k):
    f,t,n=k; here=d_of(f)
    for q in mention[n]:
        if q==k: continue
        there=d_of(q[0])
        if here.startswith('tests/') and there!=here: continue
        if t:
            if re.search(r'\.'+n+r'\(',new[q]) and carriers(t) & set(re.findall(r'\w+',new[q])): yield q
        elif there==here or re.search(r'\b'+here.split('/')[-1]+r'\.'+n+r'\b',new[q]): yield q
seen={k for k,d in new.items() if old.get(k)!=d and k in old}; todo=list(seen)
while todo:
    for q in users(todo.pop()):
        if q not in seen: seen.add(q); todo.append(q)
by=collections.defaultdict(set)
for f,t,n in seen:
    if f.startswith('tests/') and f.endswith('_test.go') and not t and re.match(r'Test[A-Z0-9_]',n) and n!='TestMain': by[d_of(f)].add(n)
open(out,'w').write(''.join(f'{d} {n}\n' for d in sorted(by) for n in sorted(by[d])))
print({k:len(v) for k,v in held.items()}); print(c,{d:len(s) for d,s in sorted(by.items())})
