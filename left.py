import os,re,subprocess,sys,collections
W=os.environ['LEGION_WORKSPACE']; tree=sys.argv[1]; parts=[a.split('=') for a in sys.argv[2:]]
TOK=re.compile(r'/api/v[12]/[A-Za-z0-9_{}/.-]{4,}|[A-Za-z_][A-Za-z0-9_]{6,}')
want={}
for name,rng in parts:
    base,tip=rng.split('..'); minus=collections.Counter(); plus=collections.Counter()
    p=subprocess.Popen(['git','-C',W,'diff','-U0','--no-renames',base,tip,'--','packages','dispatch','scripts','.github',':!*CHANGELOG.md',':!*/.changes/*'],stdout=subprocess.PIPE)
    for raw in p.stdout:
        l=raw.decode('utf8','replace')
        if l.startswith(('--- ','+++ ')): continue
        if l[:1]=='-': minus.update(set(TOK.findall(l)))
        elif l[:1]=='+': plus.update(set(TOK.findall(l)))
    assert p.wait()==0
    want[name]=set(minus)-set(plus); print(name,len(want[name]),'candidate names'); sys.stdout.flush()
every=set().union(*want.values()); at=collections.defaultdict(list); total=collections.Counter()
for d,ds,fs in os.walk(tree):
    for f in fs:
        q=os.path.join(d,f); r=os.path.relpath(q,tree)
        if '/migrations/' in r or r.endswith('CHANGELOG.md') or '/.changes/' in r or os.path.islink(q): continue
        try: s=open(q,errors='replace').read()
        except OSError: continue
        for n in set(TOK.findall(s))&every:
            total[n]+=1
            if len(at[n])<6: at[n].append(r)
for name in want:
    few=sorted(n for n in want[name] if 0<total[n]<=3)
    print('== %s: %d names in no file, %d in 1 to 3 files, %d in more'%(name,sum(total[n]==0 for n in want[name]),len(few),sum(total[n]>3 for n in want[name])))
    for n in few: print('  ',n,'|',' ; '.join(x.replace('packages/envoy/internal/dispatch/','~/') for x in at[n]))
