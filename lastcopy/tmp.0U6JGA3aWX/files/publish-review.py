from pathlib import Path
import base64, json, os, subprocess, tempfile

scratch=Path(__file__).parent
files=scratch/'review-edit.6kWsGU'
repo=Path('/work/src/legion')
gh='/work/infra9347/bin/ghx'
expected='dc87b7bd6b91b49c68656651eef7e38176d261c1'
paths=['packages/pi-legion/scripts/skill-scenarios/dispatch-blocks.go','packages/pi-legion/scripts/skill-scenarios/dispatch-blocks.ts','packages/envoy/internal/dispatch/model/BUILD.bazel','packages/envoy/internal/dispatch/blockwire/BUILD.bazel','packages/envoy/internal/dispatch/blockwire/block_attribute_wire_test.go']
removed='packages/envoy/internal/dispatch/model/block_attribute_wire_test.go'
assert not (files/removed).exists()
with tempfile.TemporaryDirectory(dir=scratch) as tmp:
    env={**os.environ,'GIT_INDEX_FILE':str(Path(tmp)/'index')}
    def git(*args, data=None):
        return subprocess.check_output(['git',*args],cwd=repo,env=env,input=data).decode().strip()
    git('read-tree',expected)
    additions=[]
    for path in paths:
        data=(files/path).read_bytes()
        oid=git('hash-object','-w','--stdin',data=data)
        git('update-index','--add','--cacheinfo','100644',oid,path)
        additions.append({'path':path,'contents':base64.b64encode(data).decode()})
    git('update-index','--force-remove','--',removed)
    tree=git('write-tree')
    diff=git('diff','--cached','--name-only','--no-renames',expected).splitlines()
    assert set(diff)==set(paths+[removed]), diff
    git('diff','--cached','--check',expected)
    if '--publish' in os.sys.argv:
        query='mutation($input: CreateCommitOnBranchInput!) { createCommitOnBranch(input:$input) { commit { oid url tree { oid } } } }'
        variables={'input':{'branch':{'repositoryNameWithOwner':'cybermonklabs/legion','branchName':'INFRA-9347/model-reach'},'expectedHeadOid':expected,'message':{'headline':'fix(dispatch): keep historical parser overlays compatible (INFRA-9347)'},'fileChanges':{'additions':additions,'deletions':[{'path':removed}]}}}
        result=json.loads(subprocess.check_output([gh,'api','graphql','--input','-'],input=json.dumps({'query':query,'variables':variables}).encode()))
        commit=result['data']['createCommitOnBranch']['commit']
        assert commit['tree']['oid']==tree, (tree,commit)
        print(f"Published {commit['oid']} with verified tree {tree}: {commit['url']}")
    else:
        print(f'Exact six-path review fix; expected tree {tree}')
