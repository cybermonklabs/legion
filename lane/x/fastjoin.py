"""fastjoin.py <head file> <branch> <solver.py|-> : join today's main into the last head of <head file> in the small repository jr.git (commits and trees of
three commits, no blobs), push it, and say what both sides changed. <head file>.main holds the main joined last."""
import os,re,runpy,subprocess,sys,tempfile,time
R=os.environ['TMPDIR']+'/i10462/jr.git'; U='https://github.com/cybermonklabs/legion'
hf,branch,solver=sys.argv[1:4]; dry='--dry' in sys.argv
t0=time.time(); N='refs/j/'+re.sub(r'\W','_',hf)+'/'
def say(*a): print(f'[{time.time()-t0:.0f} s]',*a,flush=True)
env=dict(os.environ)
def g(*a,inp=None,ok=(0,),text=True,**e):
    r=subprocess.run(['git','-C',R,*a],capture_output=True,text=text,input=inp,env={**env,**e})
    if r.returncode not in ok: sys.exit(f'git {a[:4]}: {r.stderr[:600]}')
    return r.stdout
if not os.path.exists(R+'/HEAD'):
    subprocess.run(['git','init','-q','--bare',R],check=True); g('remote','add','origin',U)
    for k,v in (('remote.origin.promisor','true'),('remote.origin.partialclonefilter','blob:none'),('extensions.partialClone','origin'),('core.repositoryformatversion','1'),('gc.auto','0'),('push.recurseSubmodules','no')): g('config',k,v)
ours=open(hf).read().split()[-1]; base=open(hf+'.main').read().split()[-1]
g('fetch','-q','--depth','1','--filter=blob:none','--no-tags','origin',f'+{ours}:{N}ours',f'+{base}:{N}base',f'+refs/heads/main:{N}main')
main=g('rev-parse',N+'main').strip(); say('main',main)
def raw(a,b):
    d={}
    f=g('diff-tree','-r','-z','--raw','--no-renames',a,b).split('\0')
    for i in range(0,len(f)-1,2):
        m=f[i][1:].split(); d[f[i+1]]=(m[1],m[3],m[0],m[2])
    return d
theirs=raw(base,main); mine=raw(base,ours); say(len(theirs),'files of main,',len(mine),'of ours')
def blob(sha): return None if set(sha)=={'0'} else subprocess.run(['git','-C',R,'cat-file','blob',sha],capture_output=True,check=True).stdout.decode()
S=runpy.run_path(solver)['SOLVE'] if solver!='-' else {}
info=[];left=[];seen=[]
want=sorted({s for p in theirs if p in mine and theirs[p][1]!=mine[p][1] for s in (theirs[p][3],theirs[p][1],mine[p][1]) if set(s)!={'0'}})
have={l.split()[0] for l in g('cat-file','--batch-check',inp='\n'.join(want)+'\n',GIT_NO_LAZY_FETCH='1').split('\n') if l and not l.endswith('missing')} if want else set()
want=[s for s in want if s not in have]
if want: g('-c','fetch.negotiationAlgorithm=noop','fetch','-q','origin','--no-tags','--no-write-fetch-head','--recurse-submodules=no','--filter=blob:none','--stdin',inp='\n'.join(want)+'\n'); say('texts fetched:',len(want))
def put(p,mode,t):
    if p.endswith('.go'):
        r=subprocess.run(['gofmt'],input=t,capture_output=True,text=True)
        if r.returncode: left.append(p+': '+r.stderr[:300]); return
        t=r.stdout
    info.append(f"{mode} {g('hash-object','-w','--stdin',inp=t).strip()}\t{p}")
def merged(p):
    b,o,m=blob(theirs[p][2] and theirs[p][3]),blob(mine[p][1]),blob(theirs[p][1])
    d=tempfile.mkdtemp(dir=os.environ['TMPDIR']); n=[]
    for k,t in (('o',o),('b',b),('m',m)):
        open(d+'/'+k,'w').write(t or ''); n.append(d+'/'+k)
    r=subprocess.run(['git','merge-file','-p','-L',ours,'-L','base','-L',main,*n],capture_output=True,text=True)
    for k in n: os.remove(k)
    os.rmdir(d); return r.stdout,r.returncode,m
for p,(mode,sha,_,_) in theirs.items():
    z=set(sha)=={'0'}
    if p not in mine or mine[p][1]==sha:
        info.append(f"0 {'0'*40}\t{p}" if z else f'{mode} {sha}\t{p}'); continue
    gone=set(mine[p][1])=={'0'}
    if gone and not z: seen.append('deleted here, changed on main: '+p); continue
    if z and not gone:
        if p in S and S[p]('', '') is None: info.append(f"0 {'0'*40}\t{p}"); continue
        left.append('changed here, deleted or moved on main: '+p); continue
    t,c,m=merged(p); seen.append(('conflict: ' if c else 'both, merged: ')+p)
    if p in S: t=S[p](t,m); c=0
    if t is None: info.append(f"0 {'0'*40}\t{p}"); continue
    if c or re.search(r'^(<<<<<<<|>>>>>>>) ',t,re.M):
        open(os.environ['TMPDIR']+'/i10462/x/fj.'+p.replace('/','_'),'w').write(t); left.append('conflict: '+p); continue
    put(p,mode,t)
for p,f in S.items():
    if p not in mine and p not in theirs: continue
    if p in mine and p not in theirs: continue
    if p in theirs and p in mine and p not in [x.split(': ',1)[-1] for x in seen+left]: pass
    if p in theirs and p in mine: continue
    e=theirs.get(p) or mine.get(p)
    cur=g('ls-tree',main if p in theirs else ours,'--',p).split()
    t=blob(cur[2]) if cur else None
    n=f(t,t) if t is not None else None
    if n is None: info.append(f"0 {'0'*40}\t{p}")
    else: put(p,cur[0],n)
print('\n'.join(seen)); 
if left: print('LEFT:\n'+'\n'.join(left)); sys.exit(1)
fd,idx=tempfile.mkstemp(dir=os.environ['TMPDIR']); os.close(fd); os.remove(idx); I=dict(GIT_INDEX_FILE=idx)
g('read-tree',ours,**I); g('update-index','--add','--index-info',inp='\n'.join(info)+'\n',**I)
tree=g('write-tree','--missing-ok',**I).strip(); os.remove(idx)
n=g('commit-tree',tree,'-p',ours,'-p',main,'-m',f'Merge main into {branch}\n\nOmp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369\nLegion-Role: implementer').strip()
say('joined',n)
if dry: sys.exit(0)
r=subprocess.run(['git','-C',R,'push','-q','origin',f'{n}:refs/heads/{branch}'],capture_output=True,text=True)
if r.returncode: sys.exit('push: '+r.stderr[-700:])
open(hf,'a').write(n+'\n'); open(hf+'.main','w').write(main+'\n'); say('pushed'); print('HEAD',n,'main',main)
