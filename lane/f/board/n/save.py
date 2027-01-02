"""save.py: push this lane's texts, scripts, label lists, head files and run results to INFRA-10462/wip-board, beside no source file."""
import glob,os,subprocess,tempfile
T='/legion/scratch/tmp/i10462'; R=T+'/jr.git'
fs=[T+'/body/board.md',T+'/body/live-legion.md',T+'/f/board.carry.md',T+'/f/common.brief.md',T+'/x/fastjoin.py',T+'/tools/runhead.sh',T+'/tools/reds.py',T+'/tools/targets.py']
for e in ('py','sh','txt','head','main','out','sha','heads'): fs+=glob.glob(f'{T}/f/board/n/*.{e}')
fs+=glob.glob(f'{T}/f/live/*.py')
env=dict(os.environ); d=tempfile.mkdtemp(); env['GIT_INDEX_FILE']=d+'/index'
def g(*a,inp=None): return subprocess.run(['git','-C',R,*a],input=inp,capture_output=True,check=True,env=env).stdout.decode().strip()
rows=[]
for f in sorted({f for f in fs if os.path.isfile(f) and os.path.getsize(f)<2_000_000}):
    rows.append(f"100644 {g('hash-object','-w',f)}\tlane/{os.path.relpath(f,T)}")
g('read-tree','--empty'); g('update-index','--add','--index-info',inp=('\n'.join(rows)+'\n').encode())
tree=g('write-tree'); os.remove(d+'/index'); os.rmdir(d)
c=g('commit-tree',tree,'-m','scratch: the texts and tools of the lane that ends the live board and the board\n\nOmp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369\nLegion-Role: implementer')
subprocess.run(['git','-C',R,'push','-q','-f','origin',f'{c}:refs/heads/INFRA-10462/wip-board'],check=True)
print(len(rows),'files',c)
