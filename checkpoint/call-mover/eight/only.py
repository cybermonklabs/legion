"""only.py <worktree> <tree before> <tree of the piece> <out file> <folder run whole>...: for each fixture of apitest that the piece changes, the tests that reach it; writes two per fixture for those that no whole folder reaches."""
import collections,io,re,subprocess,sys,tarfile
w,b,c,out,*whole=sys.argv[1:]; A='packages/envoy/internal/dispatch/api/'
def tree(commit,*paths):
    raw=subprocess.run(['git','-C',w,'archive',commit,*[A+p for p in paths]],capture_output=True,check=True).stdout
    t=tarfile.open(fileobj=io.BytesIO(raw)); return {m.name[len(A):]:t.extractfile(m).read().decode() for m in t if m.isfile() and m.name.endswith('.go')}
now=tree(c,'apitest','tests'); was=tree(b,'apitest')
DECL=re.compile(r'^func (?:\((?:\w+ )?\*?(\w+)(?:\[[^\]]*\])?\) )?(\w+).*?(?=^(?:func|var|type|const|//)|\Z)',re.M|re.S)
def decls(files): return {(f,m[1],m[2]):m[0].rstrip() for f,t in files.items() for m in DECL.finditer(t)}
old=decls(was); new=decls(now)
changed=[k for k,d in new.items() if k[0].startswith('apitest/') and k in old and old[k]!=d]
d_of=lambda f: f.rsplit('/',1)[0]
by=collections.defaultdict(list)
for k,d in new.items():
    for n in set(re.findall(r'\b(\w+)(?:\[[^\]\n]*\])?\(',d.split('\n',1)[1] if '\n' in d else d)): by[n].append(k)
makers=collections.defaultdict(set)
for (f,t,n),d in new.items():
    if f.startswith('apitest/'):
        for x in set(re.findall(r'\b[A-Z]\w+',d.split('\n',1)[0])): makers[x].add(n)
def callers(k):
    f,t,n=k; res=[]
    for q in by[n]:
        if q==k or (d_of(f).startswith('tests/') and d_of(q[0])!=d_of(f)): continue
        d=new[q]
        if t:
            if not re.search(r'\.'+n+r'\(',d): continue
            text=now[q[0]]
            if q[1]!=t and not any(re.search(r'\b'+m+r'\b',text) for m in makers[t]|{t}): continue
        elif d_of(f)!=d_of(q[0]) and not re.search(r'\b'+d_of(f).split('/')[-1]+r'\.'+n+r'\b',d): continue
        res.append(q)
    return res
pick=collections.defaultdict(set)
for k in sorted(changed):
    seen={k}; todo=[k]; tests=[]
    while todo:
        for q in callers(todo.pop(0)):
            if q not in seen:
                seen.add(q); todo.append(q)
                if q[0].endswith('_test.go') and not q[1] and re.match(r'Test[A-Z0-9_]',q[2]) and q[2]!='TestMain': tests.append(q)
    inside=[q for q in tests if d_of(q[0]) in whole]; folders=collections.Counter(d_of(q[0]) for q in tests)
    if not inside:
        for q in tests[:2]: pick[d_of(q[0])].add(q[2])
    print(f'{k[1] or ""}.{k[2]}'.lstrip('.'),f'({k[0]}): {len(inside)} tests of the whole folders;',dict(folders.most_common(4)),'' if inside else 'picked '+', '.join(q[2] for q in tests[:2]))
open(out,'w').write(''.join(f'{f} ^({"|".join(sorted(t))})$\n' for f,t in sorted(pick.items()))); print(open(out).read())
