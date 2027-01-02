import json,sys,re
seen={}
for line in open(sys.argv[1],errors='replace'):
    if '"testSummary"' not in line: continue
    try: e=json.loads(line)
    except Exception: continue
    s=e.get('testSummary') if isinstance(e,dict) else None
    if isinstance(s,dict) and 'overallStatus' in s: seen[e['id']['testSummary']['label']]=s['overallStatus']
pat=re.compile(sys.argv[2])
for l,s in sorted(seen.items()):
    if pat.search(l) or s!='PASSED': print(s,l)
print(len(seen))
