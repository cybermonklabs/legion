import subprocess,re,os,sys,collections
def g(*a): return subprocess.run(['git',*a],capture_output=True,text=True,check=True).stdout
def state(c):
    files=collections.defaultdict(set)
    builds=[]
    for p in g('ls-tree','-r','--name-only',c).split('\n'):
        d,f=os.path.split(p)
        if f.endswith('.go'): files[d].add(f)
        if f=='BUILD.bazel': builds.append(d)
    return files,builds
T,J=sys.argv[1:3]
ft,bt=state(T); fj,bj=state(J)
changed={os.path.dirname(p) for p in g('diff','--name-only',T,J).split('\n') if p.endswith('.go') or p.endswith('BUILD.bazel')}
def unl(c,d,files):
    try: b=g('show',f'{c}:{d}/BUILD.bazel')
    except Exception: return None
    names=set(re.findall(r'"([^"/:]+\.go)"',b))
    return names-files[d],files[d]-names
for d in sorted(changed):
    j=unl(J,d,fj); t=unl(T,d,ft)
    if j is None: print(d,'no BUILD, go files',len(fj[d])); continue
    miss,un=j; tun=t[1] if t else set()
    new=un-tun
    if miss or new: print(d,'missing',sorted(miss)[:5],'newly unlisted',sorted(new)[:8])
# deps of packages that are gone
gone=[d for d in bt if d not in bj and not any(x==d for x in bj)]
print('packages gone',gone)
for d in gone:
    r=subprocess.run(['git','grep','-n',f'//{d}"',J,'--','*.bazel','*.bzl'],capture_output=True,text=True).stdout
    if r: print(r[:300])
