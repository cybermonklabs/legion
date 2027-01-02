import json,re,subprocess,os
raw=open('/legion/scratch/tmp/fd/prs2.json').read()
ps={}
for part in re.split(r'(?=\{"data":)',raw):
    if part.strip():
        for p in json.JSONDecoder().raw_decode(part)[0]['data']['repository']['pullRequests']['nodes']: ps[p['number']]=p
M='packages/envoy/internal/dispatch/store/'
want=[];big=[]
for p in ps.values():
    if p['files']['pageInfo']['hasNextPage']: big.append(p['number'])
    for f in p['files']['nodes']:
        q=f['path']
        if q.startswith('packages/envoy/') and (q.endswith('.sql') or q.startswith(M+'row_security') or q.endswith('retired_indexes.go') or q.endswith('.go') and 'dispatch' in q):
            want.append((p['number'],p['headRefOid'],q))
print('files',len(want),'more than 100 files:',big)
env=dict(os.environ); env['GIT_DIR']=subprocess.check_output(['git','-C','/legion/workspaces/cybermonklabs/legion/infra-10507','rev-parse','--path-format=absolute','--git-common-dir'],text=True).strip()
names=re.compile(r'merge_bot_runner_|project_role_holder_marks|doc_conditional_edit_queue|repo_projects|events_repo_project|ci_loss_interior_scan|repositoryOf\b|artifacts_row_security_propagate')
mainhits={}
out={}
q=[]
for i in range(0,len(want),40):
    part=want[i:i+40]
    body=' '.join(f'f{j}: object(expression:"{sha}:{path}"){{... on Blob{{text}}}}' for j,(n,sha,path) in enumerate(part))
    r=subprocess.run(['gh','api','graphql','-f','query=query{repository(owner:"cybermonklabs",name:"legion"){'+body+'}}'],capture_output=True,text=True)
    try: d=json.loads(r.stdout)['data']['repository']
    except Exception: print('bad batch',i,r.stderr[:200],r.stdout[:200]); continue
    for j,(n,sha,path) in enumerate(part):
        t=(d.get(f'f{j}') or {}).get('text') or ''
        for l in t.split('\n'):
            m=names.search(l)
            if m: out.setdefault((n,path),{}).setdefault(m.group(0),0); out[(n,path)][m.group(0)]+=1
for k in sorted(out): print(k,out[k])
