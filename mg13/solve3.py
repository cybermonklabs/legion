# mg13/solve3.py: solves the carry of the join onto a newer group (mg13/mt, mg13/group); prints the tree, and the tree with the three entries
import subprocess,re,os,bisect
S='/legion/scratch/tmp/sc/'; G=['git','--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git','-c','core.packedGitLimit=48m','-c','core.packedGitWindowSize=4m','-c','core.deltaBaseCacheLimit=16m']
env=dict(os.environ,GIT_INDEX_FILE=S+'mg13/index'); env.pop('GIT_DIR',None)
def g(*a,inp=None): return subprocess.run(G+list(a),input=inp,capture_output=True,check=True,env=env).stdout
rd=lambda f:open(S+f).read().strip()
M=open(S+'mg13/mt').read().split('\n'); T=M[0]; X=rd('mg13/group'); H=rd('head24'); B='72e6d2006f'
conf=[]
for l in M[1:]:
    if not l: break
    conf.append(l)
HK=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
if os.path.exists(S+'mg13/index'): os.remove(S+'mg13/index')
g('read-tree',T)
def put(f,s):
    b=g('hash-object','-w','--stdin',inp=s.encode()).decode().strip(); g('update-index','--add','--cacheinfo',f'100644,{b},{f}')
SPEC='  dispatch_spec_source: acting(specSourceCommand),\n'
def table(m): return m[2].replace(SPEC,'')
def test(m): return m[2].replace('enabled=true ','').replace('"CORE", "architecture-sources", ','"CORE", ')
def both(m): return m[2]+m[1]
RULE={'dispatch-commands/table.ts':table,'checks/architecture_source_test.go':test,'store/migrations_written_once_test.go':both}
for f in conf:
    if f.endswith('lock_form_migrations.txt'):
        mine=[l[1:] for l in g('diff','-U0',B,H,'--',f).decode().split('\n') if l.startswith('+') and not l.startswith('+++')]
        L=g('show',f'{X}:{f}').decode().split('\n'); at=[i for i,l in enumerate(L) if re.match(r'\d{14}_',l)]; rows=L[at[0]:at[-1]+1]
        for r in mine:
            if r not in rows: rows.insert(max((i+1 for i,x in enumerate(rows) if x<r),default=0),r)
        put(f,'\n'.join(L[:at[0]]+rows+L[at[-1]+1:])); print('solved',f.split('/')[-1],len(mine)); continue
    r=next((v for k,v in RULE.items() if f.endswith(k)),None)
    if r is None: raise SystemExit(f'no rule for {f}')
    s,k=HK.subn(r,g('show',f'{T}:{f}').decode()); assert k and '<<<<<<<' not in s and '>>>>>>>' not in s,f
    if f.endswith('checks/architecture_source_test.go'): s=s.replace('CORE legion/arch@main enabled=true commit=','CORE legion/arch@main commit=')
    put(f,s); print('solved',f.split('/')[-1],k)
t=g('write-tree').decode().strip(); open(S+'mg13/tree','w').write(t); print('tree',t)
e=open(S+'mg12/entry.yaml').read(); n=0
for p in ('packages/claude-envoy','packages/pi-envoy','plugins/pi-dispatch'):
    f=p+'/.changes/unreleased/INFRA-10470-me-and-spec-sources-Changed-20270102-020000.yaml'
    if g('ls-tree',t,'--',f): put(f,e); n+=1
t2=g('write-tree').decode().strip(); open(S+'mg13/tree2','w').write(t2); print('with',n,'entries',t2)
