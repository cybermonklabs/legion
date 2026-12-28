from pathlib import Path
import base64,json,subprocess

name='INFRA-9347/model-reach'
ref='refs/heads/'+name
repository='cybermonklabs/legion'
ghx='/work/infra9347/bin/ghx'

def run(*args,inputs=None):
    return subprocess.run(args,input=inputs,check=True,capture_output=True)

def git(*args):
    return run('git',*args).stdout

def gh(*args, obj=None):
    reply=subprocess.run([ghx,'api',*args],input=json.dumps(obj).encode() if obj is not None else None,stdout=subprocess.PIPE)
    if reply.returncode:
        raise RuntimeError(f'GitHub CLI refused {args[0]} with exit {reply.returncode}: {reply.stdout.decode(errors="replace")[:800]}')
    return json.loads(reply.stdout)

base=git('rev-parse','HEAD^').decode().strip()
commit=git('rev-parse','HEAD').decode().strip()
tree=git('rev-parse','HEAD^{tree}').decode().strip()
assert git('branch','--show-current').decode().strip()==name
assert not git('status','--porcelain')
remote=git('ls-remote','--heads','origin',ref).decode().split()
if remote and remote[0]==commit:
    print('Already exists at the local commit:',commit)
    raise SystemExit(0)
assert not remote or remote[0]==base, f'refusing to overwrite unexpected remote head: {remote}'
add=[]
for row in git('diff-tree','--no-commit-id','-r','--name-status','--no-renames',commit).decode().splitlines():
    status,p=row.split('\t'); assert status in {'A','M'}, row
    data=git('show',commit+':'+p)
    add.append({'path':p,'contents':base64.b64encode(data).decode()})
assert len(add)==29, len(add)
if not remote:
    made=gh(f'repos/{repository}/git/refs','--method','POST','--input','-',obj={'ref':ref,'sha':base})
    assert made['object']['sha']==base, made['ref']
summary,_,body=git('log','-1','--format=%B').decode().partition('\n\n')
query='mutation($input: CreateCommitOnBranchInput!) { createCommitOnBranch(input:$input) { commit { oid url tree { oid } } } }'
reply=gh('graphql','--input','-',obj={'query':query,'variables':{'input':{'branch':{'repositoryNameWithOwner':repository,'branchName':name},'expectedHeadOid':base,'message':{'headline':summary,'body':body.strip()},'fileChanges':{'additions':add}}}})
new=reply['data']['createCommitOnBranch']['commit']
assert new['tree']['oid']==tree, f'remote tree mismatch: {new}'
print('Published identical tree:',new['tree']['oid'],'Remote commit:',new['oid'],new['url'])
