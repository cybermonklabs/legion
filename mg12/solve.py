# mg12/solve.py: solves the 12 conflicts of head24 with the train's group; prints the new tree
import subprocess,re,os
S='/legion/scratch/tmp/sc/'; G=['git','--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git']
env=dict(os.environ,GIT_INDEX_FILE=S+'mg12/index'); env.pop('GIT_DIR',None)
def g(*a,inp=None): return subprocess.run(G+list(a),input=inp,capture_output=True,check=True,env=env).stdout
T=open(S+'mg12/mt').readline().strip(); g('read-tree',T)
H=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def both(m):
    rows=set((m[1]+m[2]).splitlines()); return ''.join(r+'\n' for r in sorted(rows))
def group_less_spec(m):
    a='  dispatch_spec_source: acting(specSourceCommand),\n'; assert m[2].count(a)==1; return m[2].replace(a,'')
for f in open(S+'mg12/conflicts').read().split():
    if f.endswith('/spec-source.ts'): g('update-index','--force-remove',f); continue
    s=g('show',f'{T}:{f}').decode()
    how = both if f.endswith('lock_form_migrations.txt') else group_less_spec if f.endswith('/table.ts') else None
    if f.endswith('config-shapes.test.ts'):
        n=iter([2,1]); how=lambda m:m[next(n)]
    out,k=H.subn(how or (lambda m:m[1]),s); assert k and '<<<<<<<' not in out and '>>>>>>>' not in out,f
    b=g('hash-object','-w','--stdin',inp=out.encode()).decode().strip()
    mode=g('ls-tree',T,'--',f).decode().split()[0]; g('update-index','--cacheinfo',f'{mode},{b},{f}'); print(k,f.split('/')[-1])
t=g('write-tree').decode().strip(); open(S+'mg12/tree1','w').write(t); print('tree',t)
