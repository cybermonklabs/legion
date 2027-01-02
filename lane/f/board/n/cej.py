"""ce.py <worktree> <parent> <edits.py> <message>: commit edits on parent without a checkout. edits.py defines EDIT={path: f(text)->text|None}."""
import os,runpy,subprocess,sys,tempfile
w,parent,edits,msg=sys.argv[1:]
env=dict(os.environ)
def g(*a,inp=None):
    r=subprocess.run(['git','-C',w,*a],capture_output=True,text=True,input=inp,env=env)
    if r.returncode: sys.exit(f'git {a[:3]}: {r.stderr[:400]}')
    return r.stdout
fd,idx=tempfile.mkstemp(dir=os.environ['TMPDIR']); os.close(fd); os.remove(idx); env['GIT_INDEX_FILE']=idx
g('read-tree',parent)
for p,f in runpy.run_path(edits)['EDIT'].items():
    l=g('ls-files','-s',p); t=f(g('show',f'{parent}:{p}') if l else '')
    if t is None: g('update-index','--index-info',inp=f'0 {"0"*40}\t{p}\n'); continue
    b=g('hash-object','-w','--stdin',inp=t).strip()
    g('update-index','--add','--cacheinfo',f'{l.split()[0] if l else "100644"},{b},{p}')
t=g('write-tree','--missing-ok').strip(); os.remove(idx)
print(g('commit-tree',t,'-p',parent,'-m',msg+'\n\nOmp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369\nLegion-Role: implementer').strip())
