from datetime import datetime, timezone
import json, re, subprocess, sys

repo='/dev/shm/model-reach-merge.wVRchm/push'
expected='a9f12596d05d69fc46e98fa36b1b0f5379d5efaf'
main='8e170e7d71de9de4937b2da4ce58458eab8dda63'
commit='c1e61ea24fa33ef225be5ba63b061187030130dd'

def git(*args):
    return subprocess.check_output(['git',*args],cwd=repo)

assert git('rev-parse','HEAD').decode().strip()==commit
raw=git('cat-file','commit',commit).decode()
header, body=raw.split('\n\n',1)
assert header.splitlines()[1:3]==[f'parent {expected}',f'parent {main}']
assert 'gpgsig ' not in header
root=header.splitlines()[0].split()[1]
entries=[]
for row in git('diff','--no-renames','--name-status',main,commit).decode().splitlines():
    state,path=row.split('\t')
    assert state in {'A','M','D'}
    if state=='D':
        entries.append({'path':path,'mode':'100644','type':'blob','sha':None})
    else:
        meta=git('ls-tree','-z',commit,'--',path).split(b'\t',1)[0].decode().split()
        assert meta[1]=='blob' and meta[0]=='100644', (path,meta)
        text=git('show',commit+':'+path).decode()
        entries.append({'path':path,'mode':meta[0],'type':'blob','content':text})
assert 30<len(entries)<45
people={}
for role in ('author','committer'):
    name,email,epoch,offset=re.search(rf'^{role} (.+) <([^>]+)> (\d+) ([+-]\d{{4}})$',header,re.M).groups()
    assert offset=='+0000'
    date=datetime.fromtimestamp(int(epoch),timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
    people[role]={'name':name,'email':email,'date':date}
print('Two correct merge parents and',len(entries),'text paths; expected tree',root)
if '--publish' not in sys.argv:
    raise SystemExit(0)

gh='/work/infra9347/bin/ghx'
origin='cybermonklabs/legion'
branch='INFRA-9347/model-reach'
def request(relative,verb=None,data=None):
    cmd=[gh,'api',f'repos/{origin}/git/{relative}']
    if verb: cmd.extend(('--method',verb,'--input','-'))
    return json.loads(subprocess.check_output(cmd,cwd=repo,input=json.dumps(data).encode() if data is not None else None))
now=request('ref/heads/'+branch)['object']['sha']
if now==commit:
    print('Exact merge already published',commit)
    raise SystemExit(0)
assert now==expected, now
branch_tree=request('trees','POST',{'base_tree':git('rev-parse',main+'^{tree}').decode().strip(),'tree':entries})['sha']
assert branch_tree==root,(branch_tree,root)
response=request('commits','POST',{'message':body,'parents':[expected,main],'tree':branch_tree,**people})
assert response['tree']['sha']==root and [p['sha'] for p in response['parents']]==[expected,main]
assert response['sha']==commit, ('GitHub did not reproduce exact local merge commit; remote branch unchanged',response['sha'])
assert request('ref/heads/'+branch)['object']['sha']==expected
published=request('refs/heads/'+branch,'PATCH',{'sha':commit,'force':False})
assert published['object']['sha']==commit
print('Published exact two-parent merge as fast-forward',commit)
