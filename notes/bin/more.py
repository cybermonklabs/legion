import json,re,subprocess
raw=open('/legion/scratch/tmp/fd/prs2.json').read()
ps={}
for part in re.split(r'(?=\{"data":)',raw):
    if part.strip():
        for p in json.JSONDecoder().raw_decode(part)[0]['data']['repository']['pullRequests']['nodes']: ps[p['number']]=p
big=[p for p in ps.values() if p['files']['pageInfo']['hasNextPage']]
names=re.compile(r'merge_bot_runner_|project_role_holder_marks|doc_conditional_edit_queue|repo_projects|events_repo_project|ci_loss_interior_scan|repositoryOf\b|artifacts_row_security_propagate')
def q(s):
    r=subprocess.run(['gh','api','graphql','-f','query='+s],capture_output=True,text=True)
    return json.loads(r.stdout)['data']['repository']
want=[]
for p in big:
    cur=None
    for _ in range(40):
        a='' if cur is None else f',after:"{cur}"'
        d=q('query{repository(owner:"cybermonklabs",name:"legion"){pullRequest(number:%d){files(first:100%s){nodes{path changeType} pageInfo{hasNextPage endCursor}}}}}'%(p['number'],a))['pullRequest']['files']
        for f in d['nodes']:
            x=f['path']
            if x.startswith('packages/envoy/') and '/dispatch/store/' in x and (x.endswith('.sql') or 'row_security' in x) and f['changeType']!='DELETED': want.append((p['number'],p['headRefOid'],x,f['changeType']))
        if not d['pageInfo']['hasNextPage']: break
        cur=d['pageInfo']['endCursor']
print('big',len(big),'files',len(want),flush=True)
for i in range(0,len(want),40):
    part=want[i:i+40]
    body=' '.join(f'f{j}: object(expression:"{w[1]}:{w[2]}"){{... on Blob{{text}}}}' for j,w in enumerate(part))
    try: d=q('query{repository(owner:"cybermonklabs",name:"legion"){'+body+'}}')
    except Exception as e: print('bad',i,e); continue
    for j,w in enumerate(part):
        t=(d.get(f'f{j}') or {}).get('text') or ''
        c={}
        for m in names.findall(t): c[m]=c.get(m,0)+1
        if c: print(w[0],w[3],w[2].split('/store/')[1],c)
