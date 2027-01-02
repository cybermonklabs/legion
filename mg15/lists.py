# mg15/lists.py <conflicted tree> <main>: main's two migration lists plus my entries; refuses any other conflict; prints the tree
import subprocess,re,os,sys
S='/legion/scratch/tmp/sc/'; G=['git','--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git','-c','core.packedGitLimit=48m','-c','core.packedGitWindowSize=4m','-c','core.deltaBaseCacheLimit=16m']
I=S+'mg15/index'; env=dict(os.environ,GIT_INDEX_FILE=I); env.pop('GIT_DIR',None)
def g(*a,inp=None): return subprocess.run(G+list(a),input=inp,capture_output=True,check=True,env=env).stdout
T,M=sys.argv[1:3]; H=open(S+'head24').read().strip(); P='packages/envoy/internal/dispatch/store/'
ONCE,LOCK=P+'migrations_written_once_test.go',P+'testdata/lock_form_migrations.txt'
L=open(S+'mg15/mt').read().split('\n'); conf=[l for l in L[1:L.index('',1)] if l]
if set(conf)-{ONCE,LOCK}: sys.exit('another conflict: '+' '.join(sorted(set(conf)-{ONCE,LOCK})))
B=g('merge-base',H,M).decode().split()[0]
def mine(f): return [l[1:] for l in g('diff','-U0',B,H,'--',f).decode().split('\n') if l.startswith('+') and not l.startswith('+++') and l[1:].strip()]
if os.path.exists(I): os.remove(I)
g('read-tree',T)
def put(f,s): g('update-index','--cacheinfo','100644,'+g('hash-object','-w','--stdin',inp=s.encode()).decode().strip()+','+f)
if ONCE in conf:
    s=g('show',f'{M}:{ONCE}').decode().split('\n'); my=mine(ONCE)
    assert len(my)==1 and '20270102031000_architecture_sources_read_without_enabled' in my[0] and my[0] not in s,my
    last=max(i for i,l in enumerate(s) if re.match(r'\t"\d{14}_[^"]+\.up\.sql": +"',l)); assert s[last+1]=='}'
    s[last+1:last+1]=['',re.sub(r'": +"','": "',my[0])]; put(ONCE,'\n'.join(s)); open(S+'mg15/once.go','w').write('\n'.join(s)); print('once: main plus 1',file=sys.stderr)
if LOCK in conf:
    s=g('show',f'{M}:{LOCK}').decode().split('\n'); my=mine(LOCK); at=[i for i,l in enumerate(s) if re.match(r'\d{14}_',l)]; rows=s[at[0]:at[-1]+1]; n=0
    for r in my:
        assert re.match(r'\d{14}_',r),r
        if r not in rows: rows.insert(max((i+1 for i,x in enumerate(rows) if x<r),default=0),r); n+=1
    put(LOCK,'\n'.join(s[:at[0]]+rows+s[at[-1]+1:])); print('lock forms: main plus',n,'of',len(my),file=sys.stderr)
print(g('write-tree').decode().strip())
