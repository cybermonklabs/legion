import sys,zipfile,json
z=zipfile.ZipFile(sys.argv[1]); want=sys.argv[2:]
names=[n for n in z.namelist() if not n.endswith('test.xml')]
res={}
for n in names:
    if 'bep' not in n and not n.endswith(('.json','.ndjson','.jsonl')): continue
    with z.open(n) as f:
        for line in f:
            if b'testSummary' not in line and b'"completed"' not in line: continue
            try: e=json.loads(line)
            except Exception: continue
            i=e.get('id',{})
            if 'testSummary' in i:
                s=e.get('testSummary',{}); res[i['testSummary']['label']]=(s.get('overallStatus'),s.get('runCount'),s.get('totalNumCached'),s.get('shardCount'))
            elif 'targetCompleted' in i:
                l=i['targetCompleted']['label']; res.setdefault(l,('built' if e.get('completed',{}).get('success') else 'BUILD FAILED',))
for l in sorted(res):
    if not want or any(w in l for w in want): print(l,*res[l])
