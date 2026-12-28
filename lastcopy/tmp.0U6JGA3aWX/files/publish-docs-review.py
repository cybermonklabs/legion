from pathlib import Path
import base64, json, os, re, subprocess, tempfile

repo=Path('/work/src/legion')
root=Path(__file__).parent
source=root/'docs-review.SSuxVD'
base='45df7ee44dcac84ed95cdea7641fe92711d70247'
expected={
    'packages/contracts/src/dispatch-api-graph.ts':(0,6),
    'packages/daemon/internal/daemon/composed_workflows_live_test.go':(0,4),
    'scripts/e2e/docs/plan-task-size.md':(1,1),
}
with tempfile.TemporaryDirectory(dir=root) as tmp:
    env={**os.environ,'GIT_INDEX_FILE':str(Path(tmp)/'index')}
    def git(*args,data=None):
        return subprocess.check_output(['git',*args],cwd=repo,input=data,env=env)
    git('read-tree',base)
    files=[]
    for path,(added,removed) in expected.items():
        old=git('show',f'{base}:{path}')
        now=(source/path).read_bytes()
        if path.endswith('.md'):
            assert old.replace(b'packages/envoy/internal/dispatch/model/model.go` write every value',b'packages/envoy/internal/dispatch/blockwire/blockwire.go` write every value',1)==now
        else:
            strip=lambda b: [line for line in b.splitlines() if not re.match(rb'^\s*//',line)]
            assert strip(old)==strip(now), path
            assert len(old.splitlines())-len(now.splitlines())==removed, path
        oid=git('hash-object','-w','--stdin',data=now).decode().strip()
        git('update-index','--add','--cacheinfo','100644',oid,path)
        files.append({'path':path,'contents':base64.b64encode(now).decode()})
    tree=git('write-tree').decode().strip()
    git('diff','--cached','--check',base)
    actual={p:(int(a),int(r)) for a,r,p in (line.split('\t') for line in git('diff','--cached','--numstat',base).decode().splitlines())}
    assert actual==expected, actual
    print(git('diff','--cached','--stat',base).decode(),flush=True)
    request={'query':'mutation($input: CreateCommitOnBranchInput!) { createCommitOnBranch(input:$input) { commit { oid url tree { oid } } } }','variables':{'input':{'branch':{'repositoryNameWithOwner':'cybermonklabs/legion','branchName':'INFRA-9347/model-reach'},'expectedHeadOid':base,'message':{'headline':'docs(dispatch): correct moved block wire references (INFRA-9347)'},'fileChanges':{'additions':files}}}}
    result=json.loads(subprocess.check_output(['/work/infra9347/bin/ghx','api','graphql','--input','-'],input=json.dumps(request).encode()))
    commit=result['data']['createCommitOnBranch']['commit']
    assert commit['tree']['oid']==tree, (tree,commit)
    print(f"Published prose-only head {commit['oid']} with verified tree {tree}: {commit['url']}")
